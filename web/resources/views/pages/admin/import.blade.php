<?php

use App\Audit\AuditLogger;
use App\Jobs\RunImport;
use App\Models\Domain;
use App\Models\User;
use App\Models\VirtualminImport;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Number;
use Livewire\Attributes\Title;
use Livewire\Component;
use Livewire\WithFileUploads;

/**
 * Virtualmin import (admins): a backup is uploaded, or copied to the
 * agent's incoming folder, then analyzed (a dry run reading the whole
 * backup); the admin reviews the plan, picks system users, owners and
 * which sites to bring over, previews the steps and applies. An applied
 * import can be rolled back until its backup file is removed.
 */
new #[Title('Import from Virtualmin')] class extends Component {
    use WithFileUploads;

    public const USER_RE = '/^[a-z][a-z0-9]{2,15}$/';
    public const WEB_DIR_RE = '#^[a-z0-9_-]{1,32}(/[a-z0-9_-]{1,32}){0,3}$#';

    public $backup = null;

    public ?int $selected = null;

    /** @var list<array{virtualmin_user: string, user: string, owner_id: int|string|null}> */
    public array $accounts = [];

    /** @var list<array{domain: string, import: bool, php: string, web_dir: string, cert: bool, aliases: bool, mail: bool, dns: bool}> */
    public array $domains = [];

    public ?string $agentError = null;

    public function mount(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $this->selected = VirtualminImport::latest('id')->value('id');
        if ($this->selected) {
            $this->loadChoices();
        }
    }

    private function agent(): AgentClient
    {
        return app(AgentClient::class);
    }

    private function current(): ?VirtualminImport
    {
        return $this->selected ? VirtualminImport::find($this->selected) : null;
    }

    /** The agent's view of the selected import (analysis, journal). */
    private function meta(VirtualminImport $imp): ?array
    {
        try {
            return $this->agent()->import($imp->agent_id);
        } catch (AgentException $e) {
            $this->agentError = $e->getCode() === 404 ? __('The backup of this import was removed from the server.') : $e->detail();

            return null;
        }
    }

    public function select(int $id): void
    {
        $this->selected = $id;
        $this->resetErrorBag();
        $this->loadChoices();
    }

    /** Fills the form from the saved choices, or from the analysis' proposals. */
    private function loadChoices(): void
    {
        $this->accounts = $this->domains = [];
        $imp = $this->current();
        if (! $imp || ! in_array($imp->status, ['analyzed', 'previewing'], true)) {
            return;
        }
        $a = $this->meta($imp)['analysis'] ?? null;
        if (! $a) {
            return;
        }
        $saved = $imp->choices ?? [];
        $savedAcc = collect($saved['accounts'] ?? [])->keyBy('virtualmin_user');
        $savedDom = collect($saved['domains'] ?? [])->keyBy('domain');
        $default = $this->defaultPhp();
        foreach ($a['accounts'] as $acc) {
            $s = $savedAcc->get($acc['virtualmin_user']);
            $owner = User::where('username', $acc['virtualmin_user'])->value('id') ?? Auth::id();
            $this->accounts[] = ['virtualmin_user' => $acc['virtualmin_user'], 'user' => $s['user'] ?? $acc['user'], 'owner_id' => $s['owner_id'] ?? $owner];
        }
        foreach ($a['domains'] as $d) {
            if (! in_array($d['kind'] ?? '', ['server', 'sub-server', 'subdomain'], true) || ($d['exists'] ?? false)) {
                continue;
            }
            $s = $savedDom->get($d['domain']);
            $inPanel = Domain::where('domain', $d['domain'])->exists();
            $this->domains[] = [
                'domain' => $d['domain'],
                'import' => $inPanel ? false : (bool) ($s['import'] ?? $d['import']),
                'php' => $s['php'] ?? ($d['php'] ? $default : ''),
                'web_dir' => $s['web_dir'] ?? ($d['web_dir'] ?? ''),
                // the existing certificate: offered when it can be installed, ticked when browsers trust it
                'cert' => ($d['cert']['installable'] ?? false) && (bool) ($s['cert'] ?? ($d['cert']['trusted'] ?? false)),
                'aliases' => (bool) ($s['aliases'] ?? true),
                'mail' => (bool) ($s['mail'] ?? true),
                'dns' => (bool) ($s['dns'] ?? true),
            ];
        }
    }

    /**
     * Called by the poll while a job runs: when an analysis has just
     * finished, fill the form (public properties must change in an
     * action, not while rendering, to reach the page).
     */
    public function refreshPlan(): void
    {
        $imp = $this->current();
        if ($imp && $imp->status === 'analyzed' && ! $this->accounts && ! $this->domains) {
            $this->loadChoices();
        }
    }

    private function defaultPhp(): string
    {
        try {
            return (string) (collect($this->agent()->phpVersions())->last() ?? '');
        } catch (AgentException) {
            return '';
        }
    }

    private function start(VirtualminImport $imp, string $action, string $status): void
    {
        $imp->forceFill(['action' => $action, 'status' => $status, 'error' => null])->save();
        RunImport::dispatch($imp->id);
    }

    private function adopted(array $meta): void
    {
        $imp = VirtualminImport::create(['agent_id' => $meta['id'], 'file' => $meta['file'], 'size_bytes' => $meta['size'] ?? 0,
            'user_id' => Auth::id(), 'status' => 'analyzing']);
        AuditLogger::record('import.started', null, ['file' => $imp->file, 'import' => $imp->agent_id, 'size' => $imp->size_bytes], actor: Auth::user());
        $this->start($imp, 'analyze', 'analyzing');
        $this->select($imp->id);
    }

    public function uploadBackup(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $this->validate(['backup' => ['required', 'file', 'max:'.\App\Support\UploadLimit::fileKb()]]);
        $name = preg_replace('/[^A-Za-z0-9._-]/', '_', $this->backup->getClientOriginalName());
        $name = ltrim($name, '._-') ?: 'backup.tar.gz';
        $stream = fopen($this->backup->getRealPath(), 'rb');
        try {
            $meta = $this->agent()->uploadImport(mb_substr($name, 0, 200), $stream);
        } catch (AgentException $e) {
            $this->addError('backup', $e->detail());

            return;
        } finally {
            $this->backup->delete();
            $this->backup = null;
        }
        $this->adopted($meta);
    }

    public function adopt(string $name): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        try {
            $meta = $this->agent()->adoptImport($name);
        } catch (AgentException $e) {
            $this->addError('incoming', $e->detail());

            return;
        }
        $this->adopted($meta);
    }

    public function analyzeAgain(int $id): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $imp = VirtualminImport::findOrFail($id);
        if (! in_array($imp->status, ['failed', 'analyzed', 'rolled_back'], true)) {
            return;
        }
        $this->start($imp, 'analyze', 'analyzing');
        $this->select($imp->id);
    }

    private function saveChoices(VirtualminImport $imp): bool
    {
        $this->resetErrorBag();
        $this->validate([
            'accounts.*.user' => ['required', 'regex:'.self::USER_RE],
            'accounts.*.owner_id' => ['required', 'integer', 'exists:users,id'],
            'domains.*.import' => ['boolean'],
            'domains.*.php' => ['nullable', 'string', 'max:8'],
            'domains.*.web_dir' => ['nullable', 'string', 'max:140', 'regex:'.self::WEB_DIR_RE],
            'domains.*.cert' => ['boolean'],
            'domains.*.aliases' => ['boolean'],
            'domains.*.mail' => ['boolean'],
            'domains.*.dns' => ['boolean'],
        ], [
            'accounts.*.user.regex' => __('3-16 lowercase letters or digits, starting with a letter.'),
            'domains.*.web_dir.regex' => __('A relative folder such as "public" (lowercase letters, digits, _ and -, up to 4 levels).'),
        ]);
        $users = array_column($this->accounts, 'user');
        if (count($users) !== count(array_unique($users))) {
            $this->addError('accounts', __('Each account needs its own system user.'));

            return false;
        }
        foreach ($this->domains as $i => $d) {
            if ($d['import'] && Domain::where('domain', $d['domain'])->exists()) {
                $this->addError("domains.$i.import", __(':d is already a site in the panel.', ['d' => $d['domain']]));

                return false;
            }
        }
        if (! collect($this->domains)->where('import', true)->count()) {
            $this->addError('domains', __('Select at least one site to import.'));

            return false;
        }
        $imp->forceFill(['choices' => [
            'accounts' => array_map(fn ($a) => ['virtualmin_user' => $a['virtualmin_user'], 'user' => $a['user'], 'owner_id' => (int) $a['owner_id']], $this->accounts),
            'domains' => array_map(fn ($d) => ['domain' => $d['domain'], 'import' => (bool) $d['import'], 'php' => (string) ($d['php'] ?? ''), 'web_dir' => (string) ($d['web_dir'] ?? ''), 'cert' => (bool) ($d['cert'] ?? false), 'aliases' => (bool) ($d['aliases'] ?? true), 'mail' => (bool) ($d['mail'] ?? true), 'dns' => (bool) ($d['dns'] ?? true)], $this->domains),
        ]])->save();

        return true;
    }

    public function preview(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $imp = $this->current();
        if ($imp?->status !== 'analyzed' || ! $this->saveChoices($imp)) {
            return;
        }
        $this->start($imp, 'preview', 'previewing');
    }

    public function apply(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $imp = $this->current();
        if ($imp?->status !== 'analyzed' || ! $this->saveChoices($imp)) {
            return;
        }
        $this->start($imp, 'apply', 'applying');
    }

    public function rollback(int $id): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $imp = VirtualminImport::findOrFail($id);
        if (! in_array($imp->status, ['applied', 'rollback_failed'], true)) {
            return;
        }
        $this->start($imp, 'rollback', 'rolling_back');
    }

    /** Removes the backup from the server (an applied import can no longer be rolled back). */
    public function remove(int $id): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $imp = VirtualminImport::findOrFail($id);
        if ($imp->isBusy()) {
            return;
        }
        try {
            $this->agent()->deleteImport($imp->agent_id);
        } catch (AgentException $e) {
            if ($e->getCode() !== 404) {
                $this->agentError = $e->detail();

                return;
            }
        }
        AuditLogger::record('import.removed', null, ['file' => $imp->file, 'import' => $imp->agent_id, 'status' => $imp->status], actor: Auth::user());
        $imp->delete();
        if ($this->selected === $id) {
            $this->selected = null;
            $this->accounts = $this->domains = [];
        }
    }

    public function with(): array
    {
        $incoming = [];
        $incomingDir = null;
        try {
            $l = $this->agent()->imports();
            $incoming = $l['incoming'] ?? [];
            $incomingDir = $l['incoming_dir'] ?? null;
        } catch (AgentException $e) {
            $this->agentError = $e->getCode() === 503 ? $e->detail() : __('The host agent is not reachable.');
        }
        $imp = $this->current();
        $analysis = null;
        if ($imp && in_array($imp->status, ['analyzed', 'previewing', 'applying', 'applied', 'rolled_back', 'rollback_failed'], true)) {
            $analysis = $this->meta($imp)['analysis'] ?? null;
        }
        $versions = [];
        if ($imp?->status === 'analyzed') {
            try {
                $versions = $this->agent()->phpVersions();
            } catch (AgentException) {
            }
        }

        return [
            'imports' => VirtualminImport::latest('id')->limit(20)->get(),
            'incoming' => $incoming,
            'incomingDir' => $incomingDir,
            'imp' => $imp,
            'analysis' => $analysis,
            'busy' => $imp?->isBusy() ?? false,
            'owners' => User::orderBy('name')->get(['id', 'name', 'username']),
            'versions' => $versions,
            'maxUploadMb' => \App\Support\UploadLimit::fileMb(),
        ];
    }
}; ?>

<div class="flex h-full w-full flex-1 flex-col gap-4" @if ($busy) wire:poll.3s="refreshPlan" @endif>
    <x-page-header icon="arrow-down-on-square-stack" :title="__('Import from Virtualmin')" />
    <flux:text>
        {{ __('Brings sites, their files, databases and cron jobs over from a Virtualmin backup (one file per domain or a single file, .tar.gz/.tar.bz2/.tar.zst/.zip). The backup is analyzed first; nothing changes until you apply, and an applied import can be rolled back.') }}
    </flux:text>

    @if ($agentError)
        <flux:callout variant="warning" icon="exclamation-triangle" data-test="agent-error">{{ $agentError }}</flux:callout>
    @endif

    <div class="grid grid-cols-[minmax(0,1fr)] gap-4 md:grid-cols-2">
        <form wire:submit="uploadBackup" class="space-y-3 rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
            <div class="font-medium">{{ __('Upload a backup') }}</div>
            <x-upload-guard>
                <flux:input type="file" wire:model="backup" :label="__('Backup file (up to :n MB)', ['n' => $maxUploadMb])" />
            </x-upload-guard>
            @if (\App\Support\UploadLimit::phpLimitsTooLow())
                <flux:text size="sm" class="text-amber-700 dark:text-amber-400" data-test="php-limit">{{ \App\Support\UploadLimit::phpNote() }}</flux:text>
            @endif
            <flux:error name="backup" />
            <flux:button type="submit" variant="primary" size="sm" wire:loading.attr="disabled" wire:target="backup,uploadBackup">{{ __('Upload and analyze') }}</flux:button>
        </form>
        <div class="space-y-3 rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="incoming">
            <div class="font-medium">{{ __('Or copy it to the server') }}</div>
            <flux:text size="sm">
                {{ __('Bigger backups: copy them (scp, rsync) as root to') }} <code class="font-mono break-all">{{ $incomingDir ?? '…' }}</code>
            </flux:text>
            @forelse ($incoming as $f)
                <div class="flex items-center justify-between gap-2 text-sm" wire:key="in-{{ $f['name'] }}">
                    <span class="font-mono">{{ $f['name'] }} <span class="text-zinc-500">· {{ Number::fileSize($f['size']) }}</span></span>
                    <flux:button size="xs" wire:click="adopt(@js($f['name']))">{{ __('Analyze') }}</flux:button>
                </div>
            @empty
                <flux:text size="sm" class="text-zinc-500">{{ __('Nothing there yet.') }}</flux:text>
            @endforelse
            <flux:error name="incoming" />
        </div>
    </div>

    @if ($imports->count() > 1 || ($imports->count() === 1 && ! $imp))
        <div class="flex flex-wrap gap-2" data-test="import-list">
            @foreach ($imports as $i)
                <flux:button size="xs" :variant="$imp?->id === $i->id ? 'primary' : 'ghost'" wire:click="select({{ $i->id }})" wire:key="imp-{{ $i->id }}">
                    {{ $i->file }} · {{ str_replace('_', ' ', $i->status) }}
                </flux:button>
            @endforeach
        </div>
    @endif

    @if ($imp)
        <div class="space-y-4 rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="import">
            <div class="flex flex-wrap items-center justify-between gap-2">
                <div>
                    <span class="font-mono font-medium">{{ $imp->file }}</span>
                    <span class="text-sm text-zinc-500">· {{ Number::fileSize($imp->size_bytes) }} · {{ $imp->created_at->diffForHumans() }}</span>
                    <flux:badge size="sm" :color="$imp->color()" data-test="import-status">{{ str_replace('_', ' ', $imp->status) }}</flux:badge>
                </div>
                <div class="flex gap-2">
                    @if (in_array($imp->status, ['failed', 'analyzed', 'rolled_back'], true))
                        <flux:button size="sm" wire:click="analyzeAgain({{ $imp->id }})">{{ __('Analyze again') }}</flux:button>
                    @endif
                    @if (in_array($imp->status, ['applied', 'rollback_failed'], true))
                        <flux:button size="sm" variant="danger" wire:click="rollback({{ $imp->id }})"
                            wire:confirm="{{ __('Remove every site, database and cron job this import created, with their files?') }}">{{ __('Roll back') }}</flux:button>
                    @endif
                    @unless ($busy)
                        <flux:button size="sm" variant="ghost" wire:click="remove({{ $imp->id }})"
                            wire:confirm="{{ $imp->status === 'applied' ? __('Remove the backup file? The import stays, but can no longer be rolled back.') : __('Remove this backup from the server?') }}">{{ __('Remove backup') }}</flux:button>
                    @endunless
                </div>
            </div>

            @if ($busy)
                <flux:callout icon="arrow-path" data-test="busy">
                    {{ match ($imp->status) {
                        'analyzing' => __('Reading the whole backup…'),
                        'previewing' => __('Working out the steps…'),
                        'applying' => __('Importing: creating sites and databases, copying files…'),
                        'rolling_back' => __('Rolling back…'),
                        default => __('Working…'),
                    } }}
                </flux:callout>
            @endif

            @if ($imp->error)
                <flux:callout variant="danger" icon="exclamation-triangle" data-test="import-error">
                    @if ($imp->status === 'analyzed')
                        <div class="mb-1 font-medium">{{ __('The import did not go through, and nothing it started was left behind. Adjust the choices and apply again.') }}</div>
                    @endif
                    <pre class="whitespace-pre-wrap text-xs">{{ $imp->error }}</pre>
                </flux:callout>
            @endif

            @if ($analysis)
                @foreach ($analysis['notes'] ?? [] as $n)
                    <flux:callout variant="warning" icon="information-circle">{{ $n }}</flux:callout>
                @endforeach
            @endif

            @if ($imp->status === 'analyzed' && $analysis)
                <div class="space-y-2" data-test="plan-accounts">
                    <flux:heading size="lg">{{ __('Accounts') }}</flux:heading>
                    <flux:text size="sm">{{ __('Each Virtualmin server becomes a new system account here; its sub-servers become sites of the same account.') }}</flux:text>
                    <flux:error name="accounts" />
                    @foreach ($accounts as $i => $a)
                        <div class="grid items-start gap-3 md:grid-cols-3" wire:key="acc-{{ $a['virtualmin_user'] }}">
                            <div class="pt-7 text-sm">{{ __('Virtualmin user') }} <span class="font-mono">{{ $a['virtualmin_user'] ?: '—' }}</span></div>
                            <flux:input wire:model="accounts.{{ $i }}.user" :label="__('System user here')" />
                            <flux:select wire:model="accounts.{{ $i }}.owner_id" :label="__('Owner in the panel')">
                                @foreach ($owners as $o)
                                    <flux:select.option :value="$o->id">{{ $o->name }} ({{ $o->username }})</flux:select.option>
                                @endforeach
                            </flux:select>
                        </div>
                    @endforeach
                </div>

                <div class="space-y-3" data-test="plan-domains">
                    <flux:heading size="lg">{{ __('Sites') }}</flux:heading>
                    <flux:error name="domains" />
                    @php($byName = collect($analysis['domains'])->keyBy('domain'))
                    @foreach ($domains as $i => $d)
                        @php($info = $byName[$d['domain']] ?? [])
                        <div class="space-y-2 rounded-lg border border-neutral-200 p-3 dark:border-neutral-700" wire:key="dom-{{ $d['domain'] }}" data-test="plan-domain">
                            <div class="flex flex-wrap items-center gap-3">
                                <flux:checkbox wire:model="domains.{{ $i }}.import" :label="$d['domain']" />
                                <flux:badge size="sm">{{ $info['kind'] ?? '' }}</flux:badge>
                                <span class="text-xs text-zinc-500">
                                    {{ trans_choice(':n file|:n files', $info['files'] ?? 0, ['n' => $info['files'] ?? 0]) }} · {{ Number::fileSize($info['bytes'] ?? 0) }}
                                    @foreach ($info['databases'] ?? [] as $db)
                                        · {{ $db['engine'] }} {{ $db['source'] }} → <span class="font-mono">{{ $db['name'] }}</span>
                                    @endforeach
                                    @if (! empty($info['cron']))
                                        · {{ trans_choice(':n cron job|:n cron jobs', count($info['cron']), ['n' => count($info['cron'])]) }}
                                    @endif
                                    @if (! empty($info['cert']))
                                        · {{ __('certificate until :d', ['d' => \Illuminate\Support\Carbon::parse($info['cert']['not_after'])->toDateString()]) }}
                                        @if (! empty($info['cert']['issuer']))
                                            ({{ $info['cert']['issuer'] }})
                                        @endif
                                    @endif
                                </span>
                            </div>
                            <flux:error name="domains.{{ $i }}.import" />
                            <div class="grid gap-3 md:grid-cols-2">
                                <flux:select wire:model="domains.{{ $i }}.php" :label="__('PHP')">
                                    <flux:select.option value="">{{ __('None (static site)') }}</flux:select.option>
                                    @foreach ($versions as $v)
                                        <flux:select.option :value="$v">PHP {{ $v }}</flux:select.option>
                                    @endforeach
                                </flux:select>
                                <flux:input wire:model="domains.{{ $i }}.web_dir" :label="__('Web directory inside public_html')" :placeholder="__('(public_html itself)')" />
                            </div>
                            @if (! empty($info['aliases']))
                                <flux:checkbox wire:model="domains.{{ $i }}.aliases" data-test="plan-aliases"
                                    :label="__('Also serve :names (as aliases)', ['names' => implode(', ', $info['aliases'])])" />
                            @endif
                            @if (! empty($info['mailboxes']) || ($info['forwarders'] ?? 0) > 0)
                                <flux:checkbox wire:model="domains.{{ $i }}.mail" data-test="plan-mail"
                                    :label="__('Bring its mail: :boxes with their mail and passwords, :fwd', ['boxes' => trans_choice(':n mailbox|:n mailboxes', count($info['mailboxes'] ?? []), ['n' => count($info['mailboxes'] ?? [])]), 'fwd' => trans_choice(':n forwarder|:n forwarders', $info['forwarders'] ?? 0, ['n' => $info['forwarders'] ?? 0])])"
                                    :description="implode(', ', $info['mailboxes'] ?? [])" />
                            @endif
                            @if (($info['zone_records'] ?? 0) > 0)
                                <flux:checkbox wire:model="domains.{{ $i }}.dns" data-test="plan-dns"
                                    :label="__('Host its DNS zone here (:n records; addresses of the old server point here)', ['n' => $info['zone_records']])"
                                    :description="__('Nothing changes for visitors until the domain\'s name servers point to this server.')" />
                            @endif
                            @if ($info['cert']['installable'] ?? false)
                                <flux:checkbox wire:model="domains.{{ $i }}.cert" data-test="plan-cert"
                                    :label="__('Install its existing certificate and turn on HTTPS')"
                                    :description="($info['cert']['trusted'] ?? false)
                                        ? __('Covers :n. Not renewed here: switch to Let\'s Encrypt once DNS points to this server.', ['n' => implode(', ', $info['cert']['names'] ?? [])])
                                        : __('Browsers do not trust this certificate (self-signed or a private CA), so visitors would see a warning.')" />
                            @endif
                            @foreach ($info['notes'] ?? [] as $n)
                                <div class="text-xs text-amber-700 dark:text-amber-400">• {{ $n }}</div>
                            @endforeach
                        </div>
                    @endforeach
                    @foreach (collect($analysis['domains'])->filter(fn ($x) => ! in_array($x['kind'] ?? '', ['server', 'sub-server', 'subdomain'], true) || ($x['exists'] ?? false)) as $skip)
                        <div class="text-sm text-zinc-500" data-test="not-imported">{{ $skip['domain'] }}: {{ implode(' ', $skip['notes'] ?? []) }}</div>
                    @endforeach
                </div>

                @if ($imp->plan)
                    <div class="rounded-lg bg-zinc-50 p-3 dark:bg-zinc-800" data-test="plan-steps">
                        <div class="mb-1 font-medium">{{ __('An import with these choices will:') }}</div>
                        <ol class="list-decimal space-y-0.5 pl-5 text-sm">
                            @foreach ($imp->plan as $s)
                                <li>{{ $s }}</li>
                            @endforeach
                        </ol>
                    </div>
                @endif

                <div class="flex gap-2">
                    <flux:button wire:click="preview">{{ __('Preview the steps') }}</flux:button>
                    <flux:button variant="primary" wire:click="apply" wire:confirm="{{ __('Import the selected sites now?') }}">{{ __('Import') }}</flux:button>
                </div>
            @endif

            @if (in_array($imp->status, ['applied', 'rollback_failed', 'rolling_back'], true) && $imp->result)
                @php($r = $imp->result)
                <div class="space-y-2" data-test="result">
                    <flux:heading size="lg">{{ __('Imported') }}</flux:heading>
                    <ul class="list-disc pl-5 text-sm">
                        @foreach ($r['sites'] ?? [] as $s)
                            <li><span class="font-mono">{{ $s['domain'] }}</span> — {{ __('account') }} <span class="font-mono">{{ $s['user'] }}</span>, {{ $s['php'] ? 'PHP '.$s['php'] : __('static') }}@if (! empty($s['cert'])), {{ __('HTTPS with its existing certificate') }}@endif @if (! empty($s['aliases'])), {{ __('also as :names', ['names' => implode(', ', $s['aliases'])]) }}@endif</li>
                        @endforeach
                        @foreach ($r['databases'] ?? [] as $db)
                            <li>{{ $db['engine'] }} <span class="font-mono">{{ $db['name'] }}</span> {{ __('(was :s)', ['s' => $db['source']]) }}</li>
                        @endforeach
                        <li>{{ trans_choice(':n file copied|:n files copied', $r['files'] ?? 0, ['n' => $r['files'] ?? 0]) }}</li>
                        @if (($r['cron_jobs'] ?? 0) > 0)
                            <li>{{ trans_choice(':n cron job added (disabled)|:n cron jobs added (disabled)', $r['cron_jobs'], ['n' => $r['cron_jobs']]) }}</li>
                        @endif
                        @if (($r['mailboxes'] ?? 0) > 0)
                            <li data-test="result-mail">{{ __(':boxes with :msgs', ['boxes' => trans_choice(':n mailbox|:n mailboxes', $r['mailboxes'], ['n' => $r['mailboxes']]), 'msgs' => trans_choice(':n message|:n messages', $r['messages'] ?? 0, ['n' => $r['messages'] ?? 0])]) }}</li>
                        @endif
                        @if (! empty($r['zones']))
                            <li data-test="result-zones">{{ __('DNS zones hosted: :z', ['z' => implode(', ', $r['zones'])]) }}</li>
                        @endif
                    </ul>
                    @if (! empty($r['rewritten']))
                        <flux:text size="sm">{{ __('Pointed at the new databases:') }} <span class="font-mono">{{ implode(', ', $r['rewritten']) }}</span></flux:text>
                    @endif
                    @if (! empty($r['databases']))
                        <flux:text size="sm">{{ __('Database passwords are new. Configuration files that were not rewritten need the new name and a password (reset it under Databases).') }}</flux:text>
                    @endif
                    @foreach (array_merge($r['notes'] ?? [], array_map(fn ($s) => __('Skipped: :s', ['s' => $s]), $r['skipped'] ?? [])) as $n)
                        <div class="text-xs text-amber-700 dark:text-amber-400">• {{ $n }}</div>
                    @endforeach
                </div>
            @endif
        </div>
    @endif
</div>
