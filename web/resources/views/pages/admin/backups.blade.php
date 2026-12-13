<?php

use App\Audit\AuditLogger;
use App\Enums\DomainStatus;
use App\Models\BackupRun;
use App\Models\BackupSchedule;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Illuminate\Validation\Rule;
use Livewire\Attributes\Title;
use Livewire\Component;
use App\Console\Commands\RunRestoreTests;
use App\Models\PanelSetting;
use App\Models\RestoreTest;

/**
 * Backup settings (admins): the off-site S3 destination (tested by the
 * agent before it is saved; the secret never comes back), schedules, and
 * every site's recent backups and restores.
 */
new #[Title('Backup settings')] class extends Component {
    // S3 destination
    public string $endpoint = '';
    public string $region = '';
    public string $bucket = '';
    public string $prefix = '';
    public string $accessKey = '';
    public string $secretKey = '';
    public bool $pathStyle = false;
    public bool $sse = true;
    public bool $s3Configured = false;
    public ?string $s3Error = null;

    // schedule form
    public ?int $editing = null; // 0 = new
    public string $scope = 'all'; // 'all' or a domain id
    public string $destination = 'local';
    public string $frequency = 'daily';
    public int $hour = 3;
    public int $weekday = 0;
    public int $keep = 7;
    public bool $includeDatabases = true;
    public bool $enabled = true;

    public int $testDays = RunRestoreTests::DEFAULT_DAYS;

    public function mount(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $this->loadDestination();
        $this->testDays = RunRestoreTests::days();
    }

    /** How often each site's newest backup is restore-tested (0: never). */
    public function saveRestoreTests(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $this->validate(['testDays' => ['required', 'integer', 'min:0', 'max:90']]);
        PanelSetting::put('restore_test.days', (string) $this->testDays);
        AuditLogger::record('backup.restore_tests_set', null, ['days' => $this->testDays]);
        Flux::toast(variant: 'success', text: $this->testDays ? __('Restore tests every :n day(s).', ['n' => $this->testDays]) : __('Restore tests are off.'));
    }

    private function loadDestination(): void
    {
        try {
            $s3 = app(AgentClient::class)->backupDestinations()['s3'] ?? null;
        } catch (AgentException $e) {
            report($e);
            $this->s3Error = $e->getCode() === 503 ? $e->detail() : __('The host agent is not reachable.');

            return;
        }
        $this->s3Configured = $s3 !== null;
        if ($s3) {
            $this->endpoint = $s3['endpoint'] ?? '';
            $this->region = $s3['region'];
            $this->bucket = $s3['bucket'];
            $this->prefix = $s3['prefix'] ?? '';
            $this->accessKey = $s3['access_key'];
            $this->pathStyle = (bool) ($s3['path_style'] ?? false);
            $this->sse = (bool) ($s3['sse'] ?? false);
        }
        $this->secretKey = '';
    }

    public function saveDestination(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $this->validate([
            'endpoint' => ['nullable', 'url:https,http', 'max:255'],
            'region' => ['required', 'regex:/^[a-z0-9-]{2,32}$/'],
            'bucket' => ['required', 'regex:/^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/'],
            'prefix' => ['nullable', 'regex:/^[A-Za-z0-9._\/-]{0,200}$/'],
            'accessKey' => ['required', 'string', 'max:128'],
            'secretKey' => [$this->s3Configured ? 'nullable' : 'required', 'string', 'max:128'],
        ]);
        $this->s3Error = null;
        try {
            app(AgentClient::class)->setBackupDestination([
                'endpoint' => $this->endpoint, 'region' => $this->region, 'bucket' => $this->bucket, 'prefix' => trim($this->prefix, '/'),
                'access_key' => $this->accessKey, 'secret_key' => $this->secretKey, 'path_style' => $this->pathStyle, 'sse' => $this->sse,
            ]);
        } catch (AgentException $e) {
            report($e);
            $this->s3Error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');

            return;
        }
        AuditLogger::record('backup.destination_saved', null, ['bucket' => $this->bucket, 'endpoint' => $this->endpoint ?: 'aws', 'prefix' => $this->prefix]);
        $this->loadDestination();
        Flux::toast(variant: 'success', text: __('The bucket works and is saved.'));
    }

    public function removeDestination(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        if (BackupSchedule::where('destination', 's3')->exists()) {
            $this->s3Error = __('Schedules still back up to S3; change or delete them first.');

            return;
        }
        try {
            app(AgentClient::class)->setBackupDestination(null, remove: true);
        } catch (AgentException $e) {
            report($e);
            $this->s3Error = __('The host agent is not reachable.');

            return;
        }
        AuditLogger::record('backup.destination_removed', null, ['bucket' => $this->bucket]);
        $this->reset('endpoint', 'region', 'bucket', 'prefix', 'accessKey', 'secretKey', 'pathStyle', 's3Configured');
        Flux::toast(text: __('S3 destination removed. Backups already in the bucket are left there.'));
    }

    public function editSchedule(int $id = 0): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $this->resetErrorBag();
        $s = $id ? BackupSchedule::findOrFail($id) : new BackupSchedule(['destination' => 'local', 'frequency' => 'daily', 'hour' => 3, 'weekday' => 0, 'keep' => 7, 'include_databases' => true, 'enabled' => true]);
        $this->editing = $id;
        $this->scope = $s->domain_id ? (string) $s->domain_id : 'all';
        [$this->destination, $this->frequency, $this->hour, $this->weekday, $this->keep, $this->includeDatabases, $this->enabled]
            = [$s->destination, $s->frequency, (int) $s->hour, (int) ($s->weekday ?? 0), (int) $s->keep, (bool) $s->include_databases, (bool) $s->enabled];
        Flux::modal('schedule')->show();
    }

    public function saveSchedule(): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $this->validate([
            'scope' => ['required', Rule::in(array_merge(['all'], Domain::pluck('id')->map(fn ($i) => (string) $i)->all()))],
            'destination' => ['required', Rule::in($this->s3Configured ? ['local', 's3'] : ['local'])],
            'frequency' => ['required', Rule::in(['daily', 'weekly'])],
            'hour' => ['required', 'integer', 'between:0,23'],
            'weekday' => ['required', 'integer', 'between:0,6'],
            'keep' => ['required', 'integer', 'between:1,365'],
        ]);
        $s = $this->editing ? BackupSchedule::findOrFail($this->editing) : new BackupSchedule;
        $s->fill(['domain_id' => $this->scope === 'all' ? null : (int) $this->scope, 'destination' => $this->destination, 'frequency' => $this->frequency,
            'hour' => $this->hour, 'weekday' => $this->frequency === 'weekly' ? $this->weekday : null, 'keep' => $this->keep,
            'include_databases' => $this->includeDatabases, 'enabled' => $this->enabled])->save();
        AuditLogger::record('backup.schedule_saved', null, ['schedule' => $s->id, 'scope' => $this->scope, 'destination' => $this->destination,
            'when' => $s->describe(), 'keep' => $this->keep, 'enabled' => $this->enabled]);
        $this->editing = null;
        Flux::modal('schedule')->close();
    }

    public function deleteSchedule(int $id): void
    {
        abort_unless(Auth::user()->isAdmin(), 403);
        $s = BackupSchedule::findOrFail($id);
        AuditLogger::record('backup.schedule_deleted', null, ['schedule' => $s->id, 'when' => $s->describe()]);
        $s->delete();
    }

    public function with(): array
    {
        return [
            'schedules' => BackupSchedule::with('domain')->orderBy('id')->get(),
            'sites' => Domain::where('status', DomainStatus::Active)->orderBy('domain')->get(['id', 'domain']),
            'runs' => BackupRun::with('domain', 'user')->latest('id')->limit(30)->get(),
            'tests' => RestoreTest::with('domain')->whereIn('id', RestoreTest::selectRaw('max(id)')->groupBy('domain_id'))->orderByRaw("case status when 'failed' then 0 else 1 end")->orderBy('domain_id')->get(),
        ];
    }
}; ?>

<div class="flex flex-col gap-6" @if ($runs->contains(fn ($r) => $r->isActive())) wire:poll.5s @endif>
    <x-page-header icon="archive-box-arrow-down" :title="__('Backup settings')" />

    <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
        <div class="mb-3 flex items-center gap-2">
            <flux:heading size="lg">{{ __('Off-site destination (S3)') }}</flux:heading>
            <flux:badge size="sm" :color="$s3Configured ? 'green' : 'zinc'">{{ $s3Configured ? __('configured') : __('not configured') }}</flux:badge>
        </div>
        <flux:text class="mb-3">{{ __('Any S3-compatible storage: AWS S3, Backblaze B2, Wasabi, Cloudflare R2, MinIO. Saving first writes, reads, lists and deletes a test object with these credentials. Use credentials limited to this bucket.') }}</flux:text>
        @if ($s3Error)
            <flux:callout variant="danger" icon="exclamation-triangle" class="mb-3"><pre class="whitespace-pre-wrap text-sm">{{ $s3Error }}</pre></flux:callout>
        @endif
        <form wire:submit="saveDestination" class="grid gap-3 md:grid-cols-2">
            <flux:input wire:model="bucket" :label="__('Bucket')" />
            <flux:input wire:model="region" :label="__('Region')" placeholder="eu-west-2" />
            <flux:input wire:model="endpoint" :label="__('Endpoint (empty for AWS)')" placeholder="https://s3.eu-central-003.backblazeb2.com" />
            <flux:input wire:model="prefix" :label="__('Folder in the bucket')" placeholder="mycpanel/server1" />
            <flux:input wire:model="accessKey" :label="__('Access key')" autocomplete="off" />
            <flux:input type="password" wire:model="secretKey" :label="__('Secret key')" :placeholder="$s3Configured ? __('unchanged') : ''" autocomplete="new-password" />
            <flux:checkbox wire:model="pathStyle" :label="__('Path-style addressing (MinIO and most self-hosted servers)')" />
            <flux:checkbox wire:model="sse" :label="__('Ask the provider to encrypt backups at rest')" />
            <div class="flex gap-2 md:col-span-2">
                <flux:button type="submit" variant="primary">{{ __('Test and save') }}</flux:button>
                @if ($s3Configured)
                    <flux:button variant="ghost" wire:click="removeDestination" wire:confirm="{{ __('Remove the S3 destination? Backups in the bucket are not deleted.') }}">{{ __('Remove') }}</flux:button>
                @endif
            </div>
        </form>
    </div>

    <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
        <div class="mb-3 flex items-center justify-between">
            <flux:heading size="lg">{{ __('Schedules') }}</flux:heading>
            <flux:button size="sm" icon="plus" wire:click="editSchedule">{{ __('Add schedule') }}</flux:button>
        </div>
        @if ($schedules->isEmpty())
            <flux:callout variant="warning" icon="exclamation-triangle">{{ __('No schedules: sites are only backed up when someone clicks "Back up now".') }}</flux:callout>
        @endif
        <table class="w-full text-sm">
            <tbody>
            @foreach ($schedules as $s)
                <tr data-test="schedule" class="border-t border-neutral-100 dark:border-neutral-800">
                    <td class="py-2">{{ $s->domain?->domain ?? __('All sites') }}</td>
                    <td>{{ $s->describe() }}</td>
                    <td>{{ $s->destination === 's3' ? __('off-site (S3)') : __('this server') }}</td>
                    <td>{{ __('keep :n', ['n' => $s->keep]) }}{{ $s->include_databases ? '' : ' · '.__('files only') }}</td>
                    <td>{{ $s->last_run_at ? __('last :when', ['when' => $s->last_run_at->diffForHumans()]) : __('not run yet') }}</td>
                    <td><flux:badge size="sm" :color="$s->enabled ? 'green' : 'zinc'">{{ $s->enabled ? __('on') : __('off') }}</flux:badge></td>
                    <td class="text-end">
                        <flux:button size="xs" variant="ghost" wire:click="editSchedule({{ $s->id }})">{{ __('Edit') }}</flux:button>
                        <flux:button size="xs" variant="ghost" wire:click="deleteSchedule({{ $s->id }})" wire:confirm="{{ __('Delete this schedule?') }}">{{ __('Delete') }}</flux:button>
                    </td>
                </tr>
            @endforeach
            </tbody>
        </table>
        <flux:text size="sm" class="mt-2">{{ __('Times are in :tz. The scheduler must run (schedule:work or cron), and a backups queue worker.', ['tz' => config('app.timezone')]) }}</flux:text>
    </div>

    <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="restore-tests">
        <flux:heading size="lg" class="mb-2">{{ __('Restore tests') }}</flux:heading>
        <flux:text class="mb-3">{{ __('A backup only counts if it restores. Each site\'s newest backup is restored into a scratch folder and scratch databases, checked (checksums, every file of the archive, each database loaded) and removed again; the sites are not touched. A failed test is an alert for the admins and the site\'s owner.') }}</flux:text>
        <form wire:submit="saveRestoreTests" class="mb-3 flex items-end gap-2">
            <flux:input type="number" wire:model="testDays" min="0" max="90" class="max-w-40" :label="__('Every … days (0: off)')" />
            <flux:button type="submit">{{ __('Save') }}</flux:button>
        </form>
        <ul class="space-y-1 text-sm">
            @forelse ($tests as $t)
                <li><flux:badge size="sm" :color="$t->color()">{{ $t->status }}</flux:badge> {{ $t->domain?->domain }} · {{ ($t->finished_at ?? $t->created_at)->diffForHumans() }}@if ($t->backup_id) · {{ $t->backup_id }}@endif</li>
            @empty
                <li><flux:text>{{ __('No test has run yet.') }}</flux:text></li>
            @endforelse
        </ul>
    </div>

    <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
        <flux:heading size="lg" class="mb-2">{{ __('Recent backups and restores') }}</flux:heading>
        <table class="w-full text-sm">
            <tbody>
            @foreach ($runs as $r)
                <tr data-test="run" class="border-t border-neutral-100 align-top dark:border-neutral-800">
                    <td class="py-1"><flux:badge size="sm" :color="$r->color()">{{ $r->status }}</flux:badge></td>
                    <td>{{ $r->domain?->domain }}</td>
                    <td>{{ $r->kind }}{{ ($r->details['dry_run'] ?? false) ? ' ('.__('check').')' : '' }} · {{ $r->destination }}</td>
                    <td>{{ $r->schedule_id ? __('scheduled') : ($r->user?->email ?? '') }}</td>
                    <td>{{ $r->created_at->diffForHumans() }}</td>
                    <td class="max-w-md">@if ($r->error)<pre class="whitespace-pre-wrap text-xs text-red-600">{{ \Illuminate\Support\Str::limit($r->error, 400) }}</pre>@endif</td>
                </tr>
            @endforeach
            </tbody>
        </table>
    </div>

    <flux:modal name="schedule" class="max-w-lg">
        <form wire:submit="saveSchedule" class="space-y-4">
            <flux:heading size="lg">{{ $editing ? __('Edit schedule') : __('Add schedule') }}</flux:heading>
            <flux:select wire:model="scope" :label="__('Sites')">
                <flux:select.option value="all">{{ __('All sites') }}</flux:select.option>
                @foreach ($sites as $site)<flux:select.option :value="(string) $site->id">{{ $site->domain }}</flux:select.option>@endforeach
            </flux:select>
            <flux:select wire:model="destination" :label="__('Store')">
                <flux:select.option value="local">{{ __('On this server') }}</flux:select.option>
                @if ($s3Configured)<flux:select.option value="s3">{{ __('Off-site (S3)') }}</flux:select.option>@endif
            </flux:select>
            <div class="grid grid-cols-3 gap-3">
                <flux:select wire:model.live="frequency" :label="__('Every')">
                    <flux:select.option value="daily">{{ __('day') }}</flux:select.option>
                    <flux:select.option value="weekly">{{ __('week') }}</flux:select.option>
                </flux:select>
                @if ($frequency === 'weekly')
                    <flux:select wire:model="weekday" :label="__('On')">
                        @foreach ([__('Sunday'), __('Monday'), __('Tuesday'), __('Wednesday'), __('Thursday'), __('Friday'), __('Saturday')] as $i => $day)
                            <flux:select.option :value="$i">{{ $day }}</flux:select.option>
                        @endforeach
                    </flux:select>
                @endif
                <flux:input type="number" min="0" max="23" wire:model="hour" :label="__('Hour')" />
            </div>
            <flux:input type="number" min="1" max="365" wire:model="keep" :label="__('Keep the newest … backups per site')" />
            <flux:checkbox wire:model="includeDatabases" :label="__('Include each site owner\'s databases')" />
            <flux:checkbox wire:model="enabled" :label="__('Enabled')" />
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button type="submit" variant="primary">{{ __('Save') }}</flux:button>
            </div>
        </form>
    </flux:modal>
</div>
