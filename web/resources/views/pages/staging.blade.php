<?php

use App\Audit\AuditLogger;
use App\Enums\DomainStatus;
use App\Hosting\PlanLimits;
use App\Hosting\StagingConfig;
use App\Jobs\CreateStaging;
use App\Jobs\DeleteStaging;
use App\Jobs\PushStaging;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Models\SiteStaging;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Str;
use Livewire\Attributes\Title;
use Livewire\Attributes\Url;
use Livewire\Component;

/**
 * Staging copies: a site's files and chosen databases copied to another
 * site of the same account (staging.DOMAIN by default) behind a password,
 * to try changes on. Pushed back to the live site after a preview, with a
 * backup of the live site first.
 */
new #[Title('Staging')] class extends Component {
    public const LABEL_RE = '/^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$/';

    #[Url]
    public string $site = '';

    public string $label = 'staging';
    /** @var list<string> "engine:name" of the live databases to copy */
    public array $copyDatabases = [];

    public bool $pushFiles = true;
    /** @var list<string> live database names to replace */
    public array $pushDatabases = [];
    public string $pushHost = '';
    public ?array $pushPreview = null;
    public string $confirmDomain = '';

    public ?array $revealed = null;
    public ?string $error = null;

    /** Own active sites that are not themselves staging copies (an admin's: every one). */
    private function sitesQuery()
    {
        $q = Domain::where('status', DomainStatus::Active)->whereNotIn('id', SiteStaging::whereNotNull('staging_domain_id')->select('staging_domain_id'));
        if (! Auth::user()->isAdmin()) {
            $q->where('owner_id', Auth::id());
        }

        return $q->orderBy('domain');
    }

    public function mount(): void
    {
        $sites = $this->sitesQuery()->pluck('domain')->all();
        if (! in_array($this->site, $sites, true)) {
            $this->site = $sites[0] ?? '';
        }
        $this->prefill();
    }

    public function updatedSite(): void
    {
        $this->authorizeSite();
        $this->error = null;
        $this->resetErrorBag();
        $this->prefill();
    }

    private function authorizeSite(): Domain
    {
        $d = $this->sitesQuery()->with('deploy', 'owner')->where('domain', $this->site)->first();
        abort_unless($d, 403);

        return $d;
    }

    private function staging(Domain $d): ?SiteStaging
    {
        return SiteStaging::with('stagingDomain')->where('domain_id', $d->id)->first();
    }

    /** @return \Illuminate\Support\Collection<int, HostedDatabase> the account's databases, staging copies left out */
    private function accountDatabases(Domain $d)
    {
        $copies = SiteStaging::whereHas('domain', fn ($q) => $q->where('system_user', $d->system_user))->pluck('databases')
            ->flatten(1)->pluck('staging')->filter()->all();

        return HostedDatabase::where('system_user', $d->system_user)->whereNotIn('name', $copies)->orderBy('name')->get();
    }

    /** Ticks the databases the site's config uses (best effort). */
    private function prefill(): void
    {
        $this->copyDatabases = [];
        $this->pushHost = '';
        if ($this->site === '' || ! ($d = $this->sitesQuery()->where('domain', $this->site)->first())) {
            return;
        }
        $this->pushHost = $d->domain;
        try {
            $rec = collect(app(AgentClient::class)->domains())->firstWhere('domain', $d->domain);
            if (($rec['rules']['canonical'] ?? '') === 'www') {
                $this->pushHost = 'www.'.$d->domain;
            }
        } catch (AgentException) {
        }
        $names = $this->accountDatabases($d)->keyBy('name');
        foreach (StagingConfig::candidates($d->web_dir) as $rel) {
            try {
                $content = app(AgentClient::class)->readFile($d->system_user, '/domains/'.$d->domain.'/'.$rel, 1 << 20)['content'];
            } catch (AgentException) {
                continue;
            }
            $db = StagingConfig::databaseOf($rel, $content);
            if ($db !== null && $names->has($db)) {
                $this->copyDatabases[] = $names[$db]->engine.':'.$db;
            }
        }
        $this->copyDatabases = array_values(array_unique($this->copyDatabases));
    }

    public function with(): array
    {
        $d = $this->site !== '' ? $this->sitesQuery()->with('deploy')->where('domain', $this->site)->first() : null;
        $st = $d ? $this->staging($d) : null;

        return ['sites' => $this->sitesQuery()->pluck('domain'), 'live' => $d, 'staging' => $st,
            'databases' => $d ? $this->accountDatabases($d) : collect()];
    }

    private function fail(AgentException $e): void
    {
        if (! $e->isPermanent()) {
            report($e);
        }
        $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
    }

    // ---- create

    public function create(): void
    {
        $d = $this->authorizeSite();
        $this->label = Str::lower(trim($this->label));
        $this->validate(['label' => ['required', 'string', 'regex:'.self::LABEL_RE, 'not_in:www,mail']],
            ['label.regex' => __('Letters, digits and -, up to 32.')]);
        $host = $this->label.'.'.$d->domain;
        if (strlen($host) > 253 || Domain::where('domain', $host)->exists() || Domain::whereJsonContains('aliases', $host)->exists()) {
            $this->addError('label', __(':h is already in use.', ['h' => $host]));

            return;
        }
        if ($st = $this->staging($d)) {
            if ($st->status !== 'failed') {
                $this->addError('label', __(':d already has a staging copy.', ['d' => $d->domain]));

                return;
            }
            $st->delete();
        }
        $all = $this->accountDatabases($d)->keyBy(fn ($db) => $db->engine.':'.$db->name);
        $chosen = [];
        foreach ($this->copyDatabases as $key) {
            abort_unless($all->has($key), 403);
            $chosen[] = ['engine' => $all[$key]->engine, 'live' => $all[$key]->name];
        }
        $limits = app(PlanLimits::class);
        try {
            $why = $limits->refusal($d->owner, 'sites') ?? ($chosen ? $limits->refusal($d->owner, 'databases', count($chosen)) : null);
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        if ($why) {
            $this->addError('label', $why);

            return;
        }
        $st = SiteStaging::create(['domain_id' => $d->id, 'owner_id' => $d->owner_id, 'requested_by' => Auth::id(), 'host' => $host, 'databases' => $chosen]);
        AuditLogger::record('staging.requested', $d->owner, ['domain' => $d->domain, 'staging' => $host, 'databases' => array_column($chosen, 'live')]);
        CreateStaging::dispatch($st->id);
        Flux::toast(text: __('Making a staging copy of :d…', ['d' => $d->domain]));
    }

    public function dismiss(): void
    {
        $d = $this->authorizeSite();
        $st = $this->staging($d);
        abort_unless($st && $st->status === 'failed', 404);
        $st->delete();
    }

    // ---- password

    public function reveal(): void
    {
        $d = $this->authorizeSite();
        $st = $this->staging($d);
        abort_unless($st && $st->status === 'ready' && $st->auth_password !== null, 404);
        $this->revealed = ['url' => $this->url($st), 'user' => $st->auth_user, 'password' => $st->auth_password];
        $st->forceFill(['auth_password' => null])->save();
        AuditLogger::record('staging.password_shown', $d->owner, ['staging' => $st->host]);
        Flux::modal('staging-password')->show();
    }

    /** A new password for the copy, shown once. Other rules of the copy stay. */
    public function newPassword(): void
    {
        $d = $this->authorizeSite();
        $st = $this->staging($d);
        abort_unless($st && $st->status === 'ready' && $st->stagingDomain, 404);
        $agent = app(AgentClient::class);
        $password = Str::random(20);
        try {
            $rules = collect($agent->domains())->firstWhere('domain', $st->host)['rules'] ?? [];
            $protected = collect($rules['protected'] ?? [])->reject(fn ($p) => $p['path'] === '/')
                ->map(fn ($p) => ['path' => $p['path'], 'realm' => $p['realm'], 'users' => array_map(fn ($u) => ['name' => $u['name']], $p['users'])])
                ->prepend(['path' => '/', 'realm' => 'Staging copy of '.$d->domain, 'users' => [['name' => $st->auth_user ?: 'staging', 'password' => $password]]])
                ->values()->all();
            $agent->setSiteRules($st->host, ['canonical' => $rules['canonical'] ?? '', 'redirects' => $rules['redirects'] ?? [],
                'protected' => $protected, 'error_pages' => $rules['error_pages'] ?? []]);
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        $st->forceFill(['auth_password' => null, 'auth_user' => $st->auth_user ?: 'staging'])->save();
        AuditLogger::record('staging.password_reset', $d->owner, ['staging' => $st->host]);
        $this->revealed = ['url' => $this->url($st), 'user' => $st->auth_user, 'password' => $password];
        Flux::modal('staging-password')->show();
    }

    public function forgetPassword(): void
    {
        $this->revealed = null;
        Flux::modal('staging-password')->close();
    }

    public function url(SiteStaging $st): string
    {
        return ($st->stagingDomain?->https ? 'https://' : 'http://').$st->host;
    }

    // ---- push

    public function startPush(): void
    {
        $d = $this->authorizeSite();
        $st = $this->staging($d);
        abort_unless($st && $st->status === 'ready', 404);
        $this->error = null;
        $this->resetErrorBag();
        $this->pushFiles = ! $d->deploy;
        $this->pushDatabases = array_column($st->databases ?? [], 'live');
        $this->pushPreview = null;
        $this->confirmDomain = '';
        Flux::modal('push')->show();
    }

    /** @return array{0: Domain, 1: SiteStaging, 2: list<array{engine: string, from: string, to: string}>} */
    private function pushPlan(): array
    {
        $d = $this->authorizeSite();
        $st = $this->staging($d);
        abort_unless($st && $st->status === 'ready', 404);
        abort_unless(in_array($this->pushHost, [$d->domain, 'www.'.$d->domain], true), 403);
        $pairs = collect($st->databases ?? [])->whereIn('live', $this->pushDatabases)->values();
        abort_unless($pairs->count() === count(array_unique($this->pushDatabases)), 403);
        if ($d->deploy) {
            $this->pushFiles = false;
        }

        return [$d, $st, $pairs->map(fn ($p) => ['engine' => $p['engine'], 'from' => $p['staging'], 'to' => $p['live']])->all()];
    }

    public function previewPush(): void
    {
        [$d, $st, $dbs] = $this->pushPlan();
        $this->resetErrorBag();
        $this->pushPreview = null;
        if (! $this->pushFiles && ! $dbs) {
            $this->addError('pushDatabases', __('Choose the files, a database or both.'));

            return;
        }
        try {
            $this->pushPreview = app(AgentClient::class)->copySite($st->host, $d->domain, $this->pushFiles, $dbs,
                [['from' => $st->host, 'to' => $this->pushHost]], $this->pushFiles ? ($st->config_files ?? []) : [], dryRun: true);
        } catch (AgentException $e) {
            $this->addError('pushDatabases', $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.'));
        }
    }

    public function push(): void
    {
        [$d, $st, $dbs] = $this->pushPlan();
        $this->resetErrorBag();
        if (! $this->pushPreview) {
            $this->addError('confirmDomain', __('Preview the push first.'));

            return;
        }
        if (trim($this->confirmDomain) !== $d->domain) {
            $this->addError('confirmDomain', __('Type :d to confirm.', ['d' => $d->domain]));

            return;
        }
        $push = $st->last_push ?? [];
        unset($push['pending_backup']);
        $st->forceFill(['status' => 'pushing', 'error' => null, 'last_push' => $push ?: null])->save();
        $live = array_column($dbs, 'to');
        AuditLogger::record('staging.push_requested', $d->owner, ['domain' => $d->domain, 'staging' => $st->host, 'files' => $this->pushFiles, 'databases' => $live]);
        PushStaging::dispatch($st->id, $this->pushFiles, $live, $this->pushHost, Auth::id());
        $this->pushPreview = null;
        Flux::modal('push')->close();
        Flux::toast(text: __('Backing up :d, then pushing the copy…', ['d' => $d->domain]));
    }

    // ---- delete

    public function remove(): void
    {
        $d = $this->authorizeSite();
        $this->resetErrorBag();
        $st = $this->staging($d);
        abort_unless($st && $st->status === 'ready', 404);
        if (trim($this->confirmDomain) !== $st->host) {
            $this->addError('confirmDomain', __('Type :d to confirm.', ['d' => $st->host]));

            return;
        }
        $st->forceFill(['status' => 'deleting', 'error' => null])->save();
        AuditLogger::record('staging.delete_requested', $d->owner, ['staging' => $st->host]);
        DeleteStaging::dispatch($st->id, Auth::id());
        $this->confirmDomain = '';
        Flux::modal('delete-staging')->close();
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-6" @if ($staging?->busy()) wire:poll.3s @endif>
    <div>
        <x-page-header icon="document-duplicate" :title="__('Staging')" />
        <flux:text>{{ __('Copy a site to a password-protected staging site, try changes there, then push them back to the live site.') }}</flux:text>
    </div>

    @if ($sites->isEmpty())
        <flux:callout icon="information-circle">{{ __('You have no active site to copy.') }}</flux:callout>
    @else
        <div class="max-w-sm">
            <flux:select wire:model.live="site" :label="__('Site')">
                @foreach ($sites as $s)
                    <flux:select.option value="{{ $s }}">{{ $s }}</flux:select.option>
                @endforeach
            </flux:select>
        </div>

        @if ($error)
            <flux:callout variant="danger" icon="exclamation-triangle">{{ $error }}</flux:callout>
        @endif

        @if (! $staging || $staging->status === 'failed')
            @if ($staging)
                <flux:callout variant="danger" icon="x-circle" data-test="staging-failed">
                    <flux:callout.heading>{{ __('The staging copy :h could not be made', ['h' => $staging->host]) }}</flux:callout.heading>
                    <flux:callout.text>{{ $staging->error }}</flux:callout.text>
                    <x-slot name="actions"><flux:button size="sm" wire:click="dismiss">{{ __('Dismiss') }}</flux:button></x-slot>
                </flux:callout>
            @endif
            <form wire:submit="create" class="grid max-w-3xl gap-4 rounded-lg border border-zinc-200 p-4 dark:border-zinc-700">
                <flux:input.group :label="__('Address of the copy')">
                    <flux:input wire:model="label" maxlength="32" />
                    <flux:input.group.suffix>.{{ $site }}</flux:input.group.suffix>
                </flux:input.group>
                @error('label') <flux:text class="text-red-600">{{ $message }}</flux:text> @enderror
                @if ($live?->deploy)
                    <flux:callout icon="information-circle">{{ __('This site is published from Git: only its databases are copied. Deploy your branch to the copy afterwards.') }}</flux:callout>
                @endif
                <div>
                    <flux:checkbox.group wire:model="copyDatabases" :label="__('Databases to copy')">
                        @forelse ($databases as $db)
                            <flux:checkbox value="{{ $db->engine }}:{{ $db->name }}" :label="$db->name.' ('.$db->engineLabel().')'" />
                        @empty
                            <flux:text size="sm">{{ __('The account has no databases.') }}</flux:text>
                        @endforelse
                    </flux:checkbox.group>
                    <flux:text size="sm" class="mt-1">{{ __('Each gets a copy named …_stg. The ones the site\'s wp-config.php or .env uses are ticked; the copy\'s config is pointed at the copies.') }}</flux:text>
                </div>
                <div class="flex items-center justify-between gap-3">
                    <flux:text size="sm">{{ __('The copy counts as a site and its databases count against your plan. A password is generated for it.') }}</flux:text>
                    <flux:button type="submit" variant="primary" icon="document-duplicate">{{ __('Make a staging copy') }}</flux:button>
                </div>
            </form>
        @else
            <div class="max-w-3xl space-y-4 rounded-lg border border-zinc-200 p-4 dark:border-zinc-700" data-test="staging-card">
                <div class="flex flex-wrap items-center justify-between gap-3">
                    <div>
                        <flux:heading size="lg">{{ $staging->host }}</flux:heading>
                        @switch($staging->status)
                            @case('creating') <flux:badge size="sm" icon="arrow-path">{{ __('Copying…') }}</flux:badge> @break
                            @case('pushing') <flux:badge size="sm" color="amber" icon="arrow-path">{{ __('Pushing to :d…', ['d' => $site]) }}</flux:badge> @break
                            @case('deleting') <flux:badge size="sm" color="red" icon="arrow-path">{{ __('Deleting…') }}</flux:badge> @break
                            @default <flux:badge size="sm" color="green" icon="check-circle">{{ __('Ready') }}</flux:badge>
                        @endswitch
                    </div>
                    @if ($staging->status === 'ready')
                        <div class="flex flex-wrap gap-2">
                            <flux:button size="sm" icon="arrow-top-right-on-square" :href="$this->url($staging)" target="_blank">{{ __('Open') }}</flux:button>
                            @if ($staging->auth_password !== null)
                                <flux:button size="sm" variant="primary" icon="key" wire:click="reveal">{{ __('Show password') }}</flux:button>
                            @else
                                <flux:button size="sm" icon="key" wire:click="newPassword" wire:confirm="{{ __('Give the copy a new password?') }}">{{ __('New password') }}</flux:button>
                            @endif
                            <flux:button size="sm" variant="primary" icon="arrow-up-tray" wire:click="startPush">{{ __('Push to live…') }}</flux:button>
                            <flux:modal.trigger name="delete-staging"><flux:button size="sm" variant="danger" icon="trash">{{ __('Delete copy') }}</flux:button></flux:modal.trigger>
                        </div>
                    @endif
                </div>
                @if ($staging->error)
                    <flux:callout variant="danger" icon="exclamation-triangle">{{ $staging->error }}</flux:callout>
                @endif
                @foreach ($staging->notes ?? [] as $n)
                    <flux:callout variant="warning" icon="information-circle">{{ $n }}</flux:callout>
                @endforeach
                <dl class="grid gap-x-6 gap-y-2 text-sm sm:grid-cols-[max-content_1fr]">
                    <dt class="text-zinc-500">{{ __('Databases') }}</dt>
                    <dd class="font-mono text-xs">
                        @forelse ($staging->databases ?? [] as $db)
                            <div>{{ $db['live'] }} → {{ $db['staging'] ?? '…' }}</div>
                        @empty
                            –
                        @endforelse
                    </dd>
                    <dt class="text-zinc-500">{{ __('Config pointed at the copies') }}</dt>
                    <dd class="font-mono text-xs">{{ implode(', ', $staging->config_files ?? []) ?: '–' }}</dd>
                    <dt class="text-zinc-500">{{ __('Made') }}</dt>
                    <dd>{{ $staging->created_at?->diffForHumans() }}</dd>
                    @if ($staging->pushed_at)
                        <dt class="text-zinc-500">{{ __('Last pushed') }}</dt>
                        <dd>
                            {{ $staging->pushed_at->diffForHumans() }}
                            @if ($staging->last_push['backup'] ?? null)
                                · {{ __('backup before it: :b', ['b' => $staging->last_push['backup']]) }}
                            @endif
                        </dd>
                    @endif
                </dl>
            </div>
        @endif
    @endif

    <flux:modal name="push" class="w-full max-w-2xl">
        <form wire:submit="push" class="space-y-4">
            <flux:heading size="lg">{{ __('Push :h to :d?', ['h' => $staging?->host, 'd' => $site]) }}</flux:heading>
            <flux:text>{{ __('The live site is backed up first (see Backups). The chosen parts of the live site are then replaced by the copy; the live wp-config.php and .env stay as they are.') }}</flux:text>
            <flux:checkbox wire:model.live="pushFiles" :disabled="(bool) $live?->deploy" :label="__('Files')" :description="$live?->deploy ? __('Published from Git: deploy instead.') : null" />
            @if ($staging?->databases)
                <flux:checkbox.group wire:model.live="pushDatabases" :label="__('Databases (the live one is replaced by its copy)')">
                    @foreach ($staging->databases as $db)
                        <flux:checkbox value="{{ $db['live'] }}" :label="($db['staging'] ?? '').' → '.$db['live']" />
                    @endforeach
                </flux:checkbox.group>
            @endif
            <flux:select wire:model.live="pushHost" :label="__('Addresses in the databases become')">
                <flux:select.option value="{{ $site }}">{{ $site }}</flux:select.option>
                <flux:select.option value="www.{{ $site }}">www.{{ $site }}</flux:select.option>
            </flux:select>
            @error('pushDatabases') <flux:callout variant="danger" icon="exclamation-triangle">{{ $message }}</flux:callout> @enderror
            @if ($pushPreview)
                <div class="space-y-2" data-test="push-preview">
                    @foreach ($pushPreview['warnings'] ?? [] as $w)
                        <flux:callout variant="warning" icon="exclamation-triangle">{{ $w }}</flux:callout>
                    @endforeach
                    <ol class="list-decimal space-y-1 pl-5 text-sm">
                        <li>{{ __('back up :d (files and the chosen databases)', ['d' => $site]) }}</li>
                        @foreach ($pushPreview['steps'] ?? [] as $s)
                            <li>{{ $s }}</li>
                        @endforeach
                    </ol>
                </div>
                <flux:input wire:model="confirmDomain" :label="__('Type :d to confirm', ['d' => $site])" />
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button>{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button wire:click="previewPush">{{ __('Preview') }}</flux:button>
                @if ($pushPreview)
                    <flux:button type="submit" variant="danger">{{ __('Push to live') }}</flux:button>
                @endif
            </div>
        </form>
    </flux:modal>

    <flux:modal name="delete-staging" class="max-w-lg">
        <form wire:submit="remove" class="space-y-4">
            <flux:heading size="lg">{{ __('Delete :h?', ['h' => $staging?->host]) }}</flux:heading>
            <flux:text>{{ __('The copy\'s site and its databases are removed (each database is dumped first, like any deleted database). :d is not touched.', ['d' => $site]) }}</flux:text>
            <flux:input wire:model="confirmDomain" :label="__('Type :d to confirm', ['d' => $staging?->host])" />
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button>{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button type="submit" variant="danger">{{ __('Delete copy') }}</flux:button>
            </div>
        </form>
    </flux:modal>

    <flux:modal name="staging-password" class="max-w-lg" :dismissible="false" :closable="false">
        @if ($revealed)
            <div class="space-y-4" data-test="staging-password">
                <flux:heading size="lg">{{ __('Password for :u', ['u' => $revealed['url']]) }}</flux:heading>
                <flux:callout variant="warning" icon="key">{{ __('Copy it now. The panel has forgotten it; you can set a new one later.') }}</flux:callout>
                <flux:input :value="$revealed['user']" readonly copyable :label="__('User name')" />
                <flux:input :value="$revealed['password']" readonly copyable class="font-mono" :label="__('Password')" />
                <div class="flex justify-end"><flux:button variant="primary" wire:click="forgetPassword">{{ __('I have saved it') }}</flux:button></div>
            </div>
        @endif
    </flux:modal>
</div>
