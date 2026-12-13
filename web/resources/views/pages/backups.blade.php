<?php

use App\Audit\AuditLogger;
use App\Jobs\RunBackup;
use App\Jobs\RunRestore;
use App\Jobs\RunRestoreTest;
use App\Models\RestoreTest;
use App\Models\BackupRun;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Attributes\Url;
use Livewire\Component;

/**
 * Backups of a site: make one now, download, restore (previewed: the agent
 * verifies the backup first), and for admins delete. Owners see their own
 * sites; schedules and the S3 destination are in admin → Backup settings.
 */
new #[Title('Backups')] class extends Component {
    #[Url]
    public ?int $site = null;

    #[Url]
    public string $destination = 'local';

    public ?string $error = null;

    // back up now
    public ?array $backupPlan = null;
    public bool $includeDatabases = true;
    public int $keep = 7;

    // restore
    public ?string $restoreId = null;
    public bool $restoreFiles = true;
    public array $restoreDbs = [];

    public bool $restoreMail = false;

    public bool $restoreDns = false;
    public ?int $previewRunId = null;
    public string $confirmDomain = '';

    // delete (admins)
    public ?string $deleteId = null;

    public function mount(): void
    {
        $this->keep = (int) config('mycpanel.backups.default_keep');
        $sites = $this->sites();
        if (! $sites->contains('id', $this->site)) {
            $this->site = $sites->first()?->id;
        }
        if (! in_array($this->destination, ['local', 's3'], true)) {
            $this->destination = 'local';
        }
    }

    public function sites()
    {
        $q = Domain::query()->orderBy('domain');
        if (! Auth::user()->isAdmin()) {
            $q->where('owner_id', Auth::id());
        }

        return $q->get(['id', 'domain', 'owner_id', 'system_user', 'status']);
    }

    private function domain(): Domain
    {
        $d = $this->site ? Domain::find($this->site) : null;
        abort_unless($d && (Auth::user()->isAdmin() || $d->owner_id === Auth::id()), 403);
        abort_unless(in_array($this->destination, ['local', 's3'], true), 422);

        return $d;
    }

    public function s3Available(): bool
    {
        try {
            return ! empty(app(AgentClient::class)->backupDestinations()['s3']);
        } catch (AgentException $e) {
            return false;
        }
    }

    public function backups(): array
    {
        if (! $this->site) {
            return [];
        }
        try {
            $this->error = null;

            return app(AgentClient::class)->backups($this->domain()->domain, $this->destination);
        } catch (AgentException $e) {
            report($e);
            $this->error = $e->isPermanent() || $e->getCode() === 502 ? $e->detail() : __('The host agent is not reachable.');

            return [];
        }
    }

    public function runs()
    {
        return $this->site ? BackupRun::where('domain_id', $this->site)->latest('id')->limit(10)->get() : collect();
    }

    private function maxKeep(): int
    {
        return Auth::user()->isAdmin() ? 365 : (int) config('mycpanel.backups.max_keep');
    }

    public function previewBackup(): void
    {
        $d = $this->domain();
        $this->reset('backupPlan', 'error');
        try {
            $this->backupPlan = app(AgentClient::class)->backup($d->domain, $this->destination, 1, $this->includeDatabases ? null : [], dryRun: true);
        } catch (AgentException $e) {
            report($e);
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');

            return;
        }
        Flux::modal('backup-now')->show();
    }

    public function startBackup(): void
    {
        $d = $this->domain();
        $this->validate(['keep' => ['required', 'integer', 'min:1', 'max:'.$this->maxKeep()]]);
        if (BackupRun::where('domain_id', $d->id)->where('kind', 'backup')->whereIn('status', ['queued', 'running'])->exists()) {
            $this->addError('keep', __('A backup of this site is already queued.'));

            return;
        }
        $run = BackupRun::create(['domain_id' => $d->id, 'user_id' => Auth::id(), 'kind' => 'backup', 'destination' => $this->destination]);
        AuditLogger::record('backup.requested', $d->owner, ['domain' => $d->domain, 'destination' => $this->destination, 'databases' => $this->includeDatabases, 'keep' => $this->keep]);
        RunBackup::dispatch($run->id, $this->keep, $this->includeDatabases);
        Flux::modal('backup-now')->close();
        Flux::toast(text: __('Backup queued.'));
    }

    public function openRestore(string $id): void
    {
        $this->domain();
        $b = collect($this->backups())->firstWhere('id', $id);
        abort_unless($b, 404);
        $this->restoreId = $id;
        $this->restoreFiles = isset($b['files']);
        $this->restoreDbs = array_map(fn ($x) => $x['engine'].':'.$x['name'], $b['databases'] ?? []);
        // mail and DNS are replaced as a whole: chosen deliberately, never by default
        $this->restoreMail = $this->restoreDns = false;
        $this->reset('previewRunId', 'confirmDomain');
        $this->resetErrorBag();
        Flux::modal('restore')->show();
    }

    /** @return list<array{engine: string, name: string}> */
    private function chosenDbs(): array
    {
        return array_values(array_map(function ($v) {
            [$engine, $name] = array_pad(explode(':', (string) $v, 2), 2, '');
            abort_unless(in_array($engine, ['mysql', 'postgresql'], true) && preg_match('/^[a-z0-9_]{1,64}$/', $name), 422);

            return ['engine' => $engine, 'name' => $name];
        }, $this->restoreDbs));
    }

    public function previewRestore(): void
    {
        $d = $this->domain();
        abort_unless($this->restoreId && preg_match('/^\d{8}-\d{6}(-\d{1,2})?$/', $this->restoreId), 422);
        $this->resetErrorBag();
        if (! $this->restoreFiles && $this->restoreDbs === [] && ! $this->restoreMail && ! $this->restoreDns) {
            $this->addError('restoreFiles', __('Choose what to restore.'));

            return;
        }
        $run = BackupRun::create(['domain_id' => $d->id, 'user_id' => Auth::id(), 'kind' => 'restore', 'destination' => $this->destination,
            'backup_id' => $this->restoreId, 'details' => ['dry_run' => true, 'files' => $this->restoreFiles, 'databases' => $this->chosenDbs(),
                'mail' => $this->restoreMail, 'dns' => $this->restoreDns]]);
        $this->previewRunId = $run->id;
        $this->confirmDomain = '';
        RunRestore::dispatch($run->id);
    }

    public function preview(): ?BackupRun
    {
        return $this->previewRunId ? BackupRun::where('id', $this->previewRunId)->where('domain_id', $this->site)->first() : null;
    }

    public function applyRestore(): void
    {
        $d = $this->domain();
        $this->resetErrorBag();
        $p = $this->preview();
        abort_unless($p && $p->status === 'done' && ($p->details['dry_run'] ?? false), 422);
        if ($this->confirmDomain !== $d->domain) {
            $this->addError('confirmDomain', __('Type :domain to confirm.', ['domain' => $d->domain]));

            return;
        }
        // restore exactly what was previewed
        $details = ['files' => $p->details['files'], 'databases' => $p->details['databases'],
            'mail' => (bool) ($p->details['mail'] ?? false), 'dns' => (bool) ($p->details['dns'] ?? false)];
        $run = BackupRun::create(['domain_id' => $d->id, 'user_id' => Auth::id(), 'kind' => 'restore', 'destination' => $p->destination,
            'backup_id' => $p->backup_id, 'details' => $details]);
        AuditLogger::record('backup.restore_requested', $d->owner, ['domain' => $d->domain, 'id' => $p->backup_id, 'destination' => $p->destination,
            'files' => $details['files'], 'databases' => array_map(fn ($x) => $x['engine'].':'.$x['name'], $details['databases']),
            'mail' => $details['mail'], 'dns' => $details['dns']]);
        RunRestore::dispatch($run->id);
        $this->reset('previewRunId', 'restoreId', 'confirmDomain');
        Flux::modal('restore')->close();
        Flux::toast(text: __('Restore queued.'));
    }

    public function confirmDelete(string $id): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $this->deleteId = $id;
        Flux::modal('delete-backup')->show();
    }

    public function deleteBackup(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $d = $this->domain();
        try {
            app(AgentClient::class)->deleteBackup($d->domain, (string) $this->deleteId, $this->destination);
        } catch (AgentException $e) {
            report($e);
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');

            return;
        }
        AuditLogger::record('backup.deleted', $d->owner, ['domain' => $d->domain, 'id' => $this->deleteId, 'destination' => $this->destination]);
        $this->deleteId = null;
        Flux::modal('delete-backup')->close();
    }

    /** Tests the newest backup at the chosen destination now. */
    public function testRestore(): void
    {
        $d = $this->domain();
        if (RestoreTest::where('domain_id', $d->id)->whereIn('status', ['queued', 'running'])->exists()) {
            return;
        }
        $test = RestoreTest::create(['domain_id' => $d->id, 'requested_by' => Auth::id(), 'destination' => $this->destination]);
        AuditLogger::record('backup.restore_test_requested', $d->owner, ['domain' => $d->domain, 'destination' => $this->destination]);
        RunRestoreTest::dispatch($test->id);
    }

    public function with(): array
    {
        $runs = $this->runs();
        $test = $this->site ? RestoreTest::where('domain_id', $this->site)->latest('id')->first() : null;

        return [
            'siteList' => $this->sites(),
            'list' => $this->backups(),
            'runs' => $runs,
            's3' => $this->s3Available(),
            'busy' => $runs->contains(fn ($r) => $r->isActive()) || $test?->isActive(),
            'test' => $test,
            'previewRun' => $this->preview(),
        ];
    }
}; ?>


<div class="flex flex-col gap-4" @if ($busy || ($previewRun && $previewRun->isActive())) wire:poll.3s @endif>
    @php
        $fmt = function ($b) {
            if ($b === null) return '—';
            foreach (['B', 'KB', 'MB', 'GB', 'TB'] as $i => $u) {
                if ($b < 1024 ** ($i + 1) || $i === 4) return number_format($b / (1024 ** $i), $i ? 1 : 0).' '.$u;
            }
        };
    @endphp
    <div class="flex flex-wrap items-end gap-3">
        <x-page-header icon="archive-box" :title="__('Backups')" class="me-auto" />
        @if ($siteList->isNotEmpty())
            <flux:select wire:model.live="site" :label="__('Site')" class="max-w-64">
                @foreach ($siteList as $s)
                    <flux:select.option :value="$s->id">{{ $s->domain }}</flux:select.option>
                @endforeach
            </flux:select>
            <flux:select wire:model.live="destination" :label="__('Stored')" class="max-w-48">
                <flux:select.option value="local">{{ __('On this server') }}</flux:select.option>
                @if ($s3)<flux:select.option value="s3">{{ __('Off-site (S3)') }}</flux:select.option>@endif
            </flux:select>
            <flux:button variant="primary" icon="archive-box-arrow-down" wire:click="previewBackup">{{ __('Back up now') }}</flux:button>
        @endif
    </div>

    @if ($siteList->isEmpty())
        <flux:text>{{ __('You have no sites yet.') }}</flux:text>
    @endif
    @if ($error)
        <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-sm">{{ $error }}</pre></flux:callout>
    @endif

    @if ($site)
        <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
            <flux:heading size="lg" class="mb-2">{{ __('Available backups') }}</flux:heading>
            @if ($list === [])
                <flux:text>{{ __('No backups here yet.') }}</flux:text>
            @else
                <table class="w-full text-sm">
                    <thead><tr class="text-left text-zinc-500"><th>{{ __('Made') }}</th><th>{{ __('Size') }}</th><th>{{ __('Contents') }}</th><th></th></tr></thead>
                    <tbody>
                    @foreach ($list as $b)
                        <tr data-test="backup" class="border-t border-neutral-100 align-top dark:border-neutral-800">
                            <td class="py-2">{{ Carbon::parse($b['created_at'])->timezone(config('app.timezone'))->format('Y-m-d H:i') }}
                                <div class="text-xs text-zinc-500">{{ Carbon::parse($b['created_at'])->diffForHumans() }}</div></td>
                            <td>{{ $fmt($b['size_bytes'] ?? null) }}</td>
                            <td class="space-y-1">
                                @if (isset($b['files']))
                                    <a class="block underline" href="{{ route('backups.download', [$site, $b['id'], 'destination' => $destination, 'file' => $b['files']['file']]) }}">{{ __('Files') }} ({{ $fmt($b['files']['size']) }})</a>
                                @endif
                                @foreach ($b['databases'] ?? [] as $db)
                                    <a class="block underline" href="{{ route('backups.download', [$site, $b['id'], 'destination' => $destination, 'file' => $db['file']]) }}">{{ $db['engine'] }}: {{ $db['name'] }} ({{ $fmt($db['size']) }})</a>
                                @endforeach
                                @if (isset($b['mail']))
                                    <div data-test="backup-mail">{{ trans_choice('Mail: :n mailbox|Mail: :n mailboxes', $b['mail']['mailboxes'], ['n' => $b['mail']['mailboxes']]) }}@if (isset($b['mail']['folder'])) ({{ $fmt($b['mail']['folder']['size']) }})@endif</div>
                                @endif
                                @if (! empty($b['zones']))
                                    <div data-test="backup-zones">{{ __('DNS: :z', ['z' => implode(', ', array_column($b['zones'], 'domain'))]) }}</div>
                                @endif
                                @if (! empty($b['warnings']))
                                    <flux:tooltip :content="implode(' · ', $b['warnings'])"><flux:badge size="sm" color="amber">{{ trans_choice(':n warning|:n warnings', count($b['warnings']), ['n' => count($b['warnings'])]) }}</flux:badge></flux:tooltip>
                                @endif
                            </td>
                            <td class="text-end">
                                <flux:button size="sm" wire:click="openRestore('{{ $b['id'] }}')">{{ __('Restore…') }}</flux:button>
                                @if (auth()->user()->isAdmin())
                                    <flux:button size="sm" variant="ghost" icon="trash" wire:click="confirmDelete('{{ $b['id'] }}')" :aria-label="__('Delete backup')" />
                                @endif
                            </td>
                        </tr>
                    @endforeach
                    </tbody>
                </table>
            @endif
        </div>

        <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="restore-test">
            <div class="mb-2 flex flex-wrap items-center justify-between gap-2">
                <flux:heading size="lg">{{ __('Restore test') }}</flux:heading>
                <flux:button size="sm" icon="beaker" wire:click="testRestore" :disabled="$test?->isActive()">{{ __('Test the newest backup now') }}</flux:button>
            </div>
            <flux:text size="sm" class="mb-2">{{ __('The newest backup is restored into a scratch folder and scratch databases on the server, checked, and removed again; the site is not touched. This runs by itself regularly.') }}</flux:text>
            @if (! $test)
                <flux:text>{{ __('Not tested yet.') }}</flux:text>
            @else
                <div class="text-sm">
                    <flux:badge size="sm" :color="$test->color()">{{ ['queued' => __('Waiting'), 'running' => __('Testing…'), 'passed' => __('Passed'), 'failed' => __('Failed'), 'none' => __('Nothing to test')][$test->status] ?? $test->status }}</flux:badge>
                    @if ($test->backup_id) {{ __('backup :id', ['id' => $test->backup_id]) }} · @endif
                    {{ $test->destination === 's3' ? __('off-site') : __('on this server') }} · {{ ($test->finished_at ?? $test->created_at)->diffForHumans() }}
                </div>
                @if ($test->error)<pre class="mt-1 whitespace-pre-wrap text-xs text-red-600">{{ $test->error }}</pre>@endif
                <ul class="mt-2 space-y-1 text-sm">
                    @foreach ($test->checks ?? [] as $c)
                        <li data-test="restore-check"><flux:icon :name="$c['ok'] ? 'check-circle' : 'x-circle'" variant="micro" class="inline {{ $c['ok'] ? 'text-green-600' : 'text-red-600' }}" /> <span class="font-medium">{{ $c['item'] }}</span>: {{ $c['detail'] }}</li>
                    @endforeach
                </ul>
            @endif
        </div>

        <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
            <flux:heading size="lg" class="mb-2">{{ __('Recent activity') }}</flux:heading>
            @if ($runs->isEmpty())
                <flux:text>{{ __('Nothing yet.') }}</flux:text>
            @endif
            <ul class="space-y-2 text-sm">
                @foreach ($runs as $r)
                    <li data-test="run">
                        <flux:badge size="sm" :color="$r->color()">{{ $r->status }}</flux:badge>
                        {{ $r->kind === 'restore' ? (($r->details['dry_run'] ?? false) ? __('Restore check of :id', ['id' => $r->backup_id]) : __('Restore of :id', ['id' => $r->backup_id])) : __('Backup') }}
                        · {{ $r->destination === 's3' ? __('off-site') : __('on this server') }}
                        · {{ $r->created_at->diffForHumans() }}{{ $r->schedule_id ? ' · '.__('scheduled') : '' }}
                        @if ($r->size_bytes) · {{ $fmt($r->size_bytes) }} @endif
                        @if ($r->error)<pre class="mt-1 whitespace-pre-wrap text-xs text-red-600">{{ $r->error }}</pre>@endif
                        @foreach ($r->details['warnings'] ?? [] as $w)<div class="text-xs text-amber-600">{{ $w }}</div>@endforeach
                        @if (! empty($r->details['safety_copy']) && ! ($r->details['dry_run'] ?? false))
                            <div class="text-xs text-zinc-500">{{ __('The files from before the restore are kept in :path until the next restore.', ['path' => $r->details['safety_copy']]) }}</div>
                        @endif
                    </li>
                @endforeach
            </ul>
        </div>
    @endif

    <flux:modal name="backup-now" class="max-w-lg">
        <div class="space-y-4">
            <flux:heading size="lg">{{ __('Back up now') }}</flux:heading>
            @if ($backupPlan)
                <ol class="list-decimal space-y-1 ps-6 text-sm">@foreach ($backupPlan['steps'] as $s)<li>{{ $s }}</li>@endforeach</ol>
                <flux:text>{{ __('About :size before compression.', ['size' => $fmt($backupPlan['estimated_bytes'] ?? 0)]) }}</flux:text>
            @endif
            <flux:checkbox wire:model.live="includeDatabases" wire:change="previewBackup" :label="__('Include the site owner\'s databases')" />
            <flux:input type="number" wire:model="keep" min="1" :max="auth()->user()->isAdmin() ? 365 : config('mycpanel.backups.max_keep')" :label="__('Keep the newest … backups of this site here')" />
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button variant="primary" wire:click="startBackup">{{ __('Start backup') }}</flux:button>
            </div>
        </div>
    </flux:modal>

    <flux:modal name="restore" class="max-w-xl">
        <div class="space-y-4">
            <flux:heading size="lg">{{ __('Restore backup :id', ['id' => $restoreId]) }}</flux:heading>
            @if (! $previewRun)
                <flux:text>{{ __('Choose what to put back. Nothing changes until you have seen the check and confirmed.') }}</flux:text>
                <flux:checkbox wire:model="restoreFiles" :label="__('The site\'s files (logs stay as they are)')" />
                @foreach ((collect($list)->firstWhere('id', $restoreId)['databases'] ?? []) as $db)
                    <flux:checkbox wire:model="restoreDbs" :value="$db['engine'].':'.$db['name']" :label="__('Database :name (:engine)', ['name' => $db['name'], 'engine' => $db['engine']])" />
                @endforeach
                @php($chosen = collect($list)->firstWhere('id', $restoreId) ?? [])
                @if (isset($chosen['mail']))
                    <flux:checkbox wire:model="restoreMail" :label="__('Mail: the mailboxes, their mail, forwarders, filters and DKIM key (replaces the current ones; the current mail is kept aside)')" />
                @endif
                @if (! empty($chosen['zones']))
                    <flux:checkbox wire:model="restoreDns" :label="__('DNS records of :z (replaces the current ones)', ['z' => implode(', ', array_column($chosen['zones'], 'domain'))])" />
                @endif
                <flux:error name="restoreFiles" />
                <div class="flex justify-end gap-2">
                    <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                    <flux:button variant="primary" wire:click="previewRestore">{{ __('Check the backup') }}</flux:button>
                </div>
            @elseif ($previewRun->isActive())
                <flux:text data-test="checking"><flux:icon.arrow-path class="inline size-4 animate-spin" /> {{ __('Verifying the backup (downloading it first if it is off-site)…') }}</flux:text>
            @elseif ($previewRun->status === 'failed')
                <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $previewRun->error }}</pre></flux:callout>
                <div class="flex justify-end"><flux:modal.close><flux:button>{{ __('Close') }}</flux:button></flux:modal.close></div>
            @else
                @php($plan = $previewRun->details['plan'] ?? [])
                <div class="space-y-1 text-sm" data-test="restore-plan">
                    @if ($plan['archive'] ?? null)
                        <div>{{ __('Files: :n files, :size (now: :current).', ['n' => $plan['archive']['files'], 'size' => $fmt($plan['archive']['bytes']), 'current' => $fmt($plan['current_bytes'] ?? 0)]) }}</div>
                    @endif
                    @foreach ($plan['databases'] ?? [] as $db)
                        <div>{{ __('Database :name: replaced with the backup (:size dump); the current contents are dumped first.', ['name' => $db['name'], 'size' => $fmt($db['bytes'])]) }}</div>
                    @endforeach
                    @if ($plan['mail_archive'] ?? null)
                        <div>{{ __('Mail: :n messages and files, :size; the current mail is kept aside until the next restore.', ['n' => $plan['mail_archive']['files'], 'size' => $fmt($plan['mail_archive']['bytes'])]) }}</div>
                    @endif
                    @if (! empty($plan['zones']))
                        <div>{{ __('DNS: the records of :z.', ['z' => implode(', ', $plan['zones'])]) }}</div>
                    @endif
                </div>
                @foreach ($plan['warnings'] ?? [] as $w)<flux:callout variant="warning" icon="exclamation-triangle">{{ $w }}</flux:callout>@endforeach
                <details class="text-sm"><summary class="cursor-pointer text-zinc-500">{{ __('Steps') }}</summary>
                    <ol class="mt-1 list-decimal space-y-1 ps-6">@foreach ($plan['steps'] ?? [] as $s)<li>{{ $s }}</li>@endforeach</ol></details>
                <flux:input wire:model="confirmDomain" :label="__('Type :domain to restore', ['domain' => $siteList->firstWhere('id', $site)?->domain])" autocomplete="off" />
                <div class="flex justify-end gap-2">
                    <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                    <flux:button variant="danger" wire:click="applyRestore">{{ __('Restore') }}</flux:button>
                </div>
            @endif
        </div>
    </flux:modal>

    <flux:modal name="delete-backup" class="max-w-md">
        <div class="space-y-4">
            <flux:heading size="lg">{{ __('Delete backup :id?', ['id' => $deleteId]) }}</flux:heading>
            <flux:text>{{ __('It cannot be recovered.') }}</flux:text>
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button variant="danger" wire:click="deleteBackup">{{ __('Delete') }}</flux:button>
            </div>
        </div>
    </flux:modal>
</div>
