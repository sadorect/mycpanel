<?php

use App\Hosting\PlanLimits;
use App\Audit\AuditLogger;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Attributes\Url;
use Livewire\Component;

/**
 * Scheduled jobs per hosting account. Owners manage their own accounts;
 * admins any account. The agent stores the jobs and writes the crontab.
 */
new #[Title('Cron jobs')] class extends Component {
    #[Url]
    public string $account = '';

    public ?string $editingId = null; // '' = new job
    public string $schedule = '*/5 * * * *';
    public string $command = '';
    public int $timeoutMin = 60;
    public bool $allowOverlap = false;
    public bool $enabled = true;
    public ?string $error = null;

    /** @return list<string> */
    public function accounts(): array
    {
        $q = Domain::query();
        if (! Auth::user()->isAdmin()) {
            $q->where('owner_id', Auth::id());
        }

        return $q->orderBy('system_user')->distinct()->pluck('system_user')->all();
    }

    public function mount(): void
    {
        $accounts = $this->accounts();
        if (! in_array($this->account, $accounts, true)) {
            $this->account = $accounts[0] ?? '';
        }
    }

    private function authorizeAccount(): void
    {
        abort_unless($this->account !== '' && in_array($this->account, $this->accounts(), true), 403);
    }

    private function jobs(): array
    {
        return app(AgentClient::class)->cronJobs($this->account);
    }

    private function save(array $jobs, string $event, array $meta): bool
    {
        $this->error = null;
        try {
            app(AgentClient::class)->setCronJobs($this->account, $jobs);
        } catch (AgentException $e) {
            report($e);
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');

            return false;
        }
        $owner = Domain::where('system_user', $this->account)->first()?->owner;
        AuditLogger::record($event, $owner, ['account' => $this->account] + $meta);

        return true;
    }

    public function edit(string $id = ''): void
    {
        $this->authorizeAccount();
        $this->resetErrorBag();
        $this->error = null;
        $job = collect($this->jobs())->firstWhere('id', $id);
        $this->editingId = $id;
        $this->schedule = $job['schedule'] ?? '*/5 * * * *';
        $this->command = $job['command'] ?? '';
        $this->timeoutMin = $job['timeout_min'] ?? 60;
        $this->allowOverlap = $job['allow_overlap'] ?? false;
        $this->enabled = $job['enabled'] ?? true;
        Flux::modal('cron-job')->show();
    }

    public function saveJob(): void
    {
        $this->authorizeAccount();
        $this->validate([
            'schedule' => ['required', 'string', 'max:100'],
            'command' => ['required', 'string', 'max:1000', 'not_regex:/[\r\n]/'],
            'timeoutMin' => ['integer', 'min:1', 'max:1440'],
        ]);
        $job = ['id' => $this->editingId ?: '', 'schedule' => $this->schedule, 'command' => $this->command,
            'timeout_min' => $this->timeoutMin, 'allow_overlap' => $this->allowOverlap, 'enabled' => $this->enabled];
        $jobs = collect($this->jobs());
        if (! $this->editingId) {
            try {
                $this->error = app(PlanLimits::class)->refusal(Domain::where('system_user', $this->account)->first()?->owner, 'cron_jobs');
            } catch (AgentException $e) {
                report($e);
                $this->error = __('The host agent is not reachable.');
            }
            if ($this->error) {
                Flux::modal('cron-job')->close();

                return;
            }
        }
        $jobs = $this->editingId ? $jobs->map(fn ($j) => $j['id'] === $this->editingId ? $job : $j) : $jobs->push($job);
        if ($this->save($jobs->all(), $this->editingId ? 'cron.job_updated' : 'cron.job_added', ['schedule' => $this->schedule, 'command' => mb_substr($this->command, 0, 200)])) {
            Flux::modal('cron-job')->close();
            Flux::toast(variant: 'success', text: __('Cron jobs saved.'));
            $this->editingId = null;
        }
    }

    public function toggle(string $id): void
    {
        $this->authorizeAccount();
        $jobs = collect($this->jobs())->map(fn ($j) => $j['id'] === $id ? ['enabled' => ! $j['enabled']] + $j : $j)->all();
        $this->save($jobs, 'cron.job_toggled', ['id' => $id]);
    }

    public function delete(string $id): void
    {
        $this->authorizeAccount();
        $jobs = collect($this->jobs())->reject(fn ($j) => $j['id'] === $id)->values()->all();
        $this->save($jobs, 'cron.job_deleted', ['id' => $id]);
    }

    public function with(): array
    {
        $jobs = [];
        $agentError = null;
        if ($this->account !== '') {
            $this->authorizeAccount();
            try {
                $jobs = $this->jobs();
            } catch (AgentException $e) {
                if ($e->getCode() !== 503) {
                    report($e);
                }
                $agentError = $e->getCode() === 503 ? __('Cron management is not enabled on the agent (start it with --cron).') : __('The host agent is not reachable.');
            }
        }

        return ['jobs' => $jobs, 'accountList' => $this->accounts(), 'agentError' => $agentError];
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4">
    <flux:heading size="xl">{{ __('Cron jobs') }}</flux:heading>
    @if (! $accountList)
        <flux:text>{{ __('You have no sites yet.') }}</flux:text>
    @else
        <div class="flex items-end gap-3">
            @if (count($accountList) > 1)
                <flux:select wire:model.live="account" :label="__('Account')" class="max-w-xs">
                    @foreach ($accountList as $a)
                        <flux:select.option :value="$a">{{ $a }}</flux:select.option>
                    @endforeach
                </flux:select>
            @endif
            <flux:button variant="primary" icon="plus" wire:click="edit('')">{{ __('Add job') }}</flux:button>
        </div>
        <flux:text size="sm">{{ __('Jobs run as :u from the home directory; output goes to ~/logs/cron.log. A run is skipped while the previous one is still going, unless overlap is allowed.', ['u' => $account]) }}</flux:text>
        @if ($agentError)
            <flux:callout variant="warning" icon="exclamation-triangle">{{ $agentError }}</flux:callout>
        @endif
        @if ($error)
            <flux:callout variant="danger" icon="exclamation-triangle">{{ $error }}</flux:callout>
        @endif

        <flux:table>
            <flux:table.columns>
                <flux:table.column>{{ __('Schedule') }}</flux:table.column>
                <flux:table.column>{{ __('Command') }}</flux:table.column>
                <flux:table.column>{{ __('Timeout') }}</flux:table.column>
                <flux:table.column></flux:table.column>
            </flux:table.columns>
            <flux:table.rows>
                @forelse ($jobs as $j)
                    <flux:table.row :key="$j['id']" data-test="cron-job">
                        <flux:table.cell class="font-mono">{{ $j['schedule'] }}</flux:table.cell>
                        <flux:table.cell class="max-w-md truncate font-mono text-xs" :class="$j['enabled'] ? '' : 'line-through opacity-60'">{{ $j['command'] }}</flux:table.cell>
                        <flux:table.cell>{{ $j['timeout_min'] }} min</flux:table.cell>
                        <flux:table.cell>
                            <div class="flex justify-end gap-2">
                                <flux:button size="sm" wire:click="toggle('{{ $j['id'] }}')">{{ $j['enabled'] ? __('Pause') : __('Resume') }}</flux:button>
                                <flux:button size="sm" wire:click="edit('{{ $j['id'] }}')">{{ __('Edit') }}</flux:button>
                                <flux:button size="sm" variant="danger" wire:click="delete('{{ $j['id'] }}')" wire:confirm="{{ __('Delete this job?') }}">{{ __('Delete') }}</flux:button>
                            </div>
                        </flux:table.cell>
                    </flux:table.row>
                @empty
                    <flux:table.row>
                        <flux:table.cell colspan="4">{{ __('No jobs yet.') }}</flux:table.cell>
                    </flux:table.row>
                @endforelse
            </flux:table.rows>
        </flux:table>
    @endif

    <flux:modal name="cron-job" class="max-w-xl">
        <form wire:submit="saveJob" class="space-y-4">
            <flux:heading size="lg">{{ $editingId ? __('Edit job') : __('New job') }}</flux:heading>
            <flux:input wire:model="schedule" class="font-mono" :label="__('Schedule')" :description="__('minute hour day month weekday, e.g. */5 * * * * (every 5 minutes) or @daily')" />
            <flux:input wire:model="command" class="font-mono" :label="__('Command')" placeholder="php domains/example.com/public_html/artisan schedule:run" />
            <div class="grid grid-cols-2 gap-3">
                <flux:input type="number" wire:model="timeoutMin" :label="__('Timeout (minutes)')" min="1" max="1440" />
                <div class="space-y-2 pt-6">
                    <flux:checkbox wire:model="enabled" :label="__('Enabled')" />
                    <flux:checkbox wire:model="allowOverlap" :label="__('Allow overlapping runs')" />
                </div>
            </div>
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle">{{ $error }}</flux:callout>
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button type="submit" variant="primary">{{ __('Save') }}</flux:button>
            </div>
        </form>
    </flux:modal>
</div>
