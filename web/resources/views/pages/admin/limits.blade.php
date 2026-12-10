<?php

use App\Audit\AuditLogger;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

new #[Title('Resource limits')] class extends Component {
    /** The account being edited; '' edits the defaults. */
    public ?string $account = null;
    public bool $custom = true;
    public array $form = ['cpu_percent' => 0, 'memory_mb' => 0, 'tasks' => 0, 'disk_mb' => 0];
    public ?array $preview = null;
    public ?string $error = null;

    public function edit(string $user): void
    {
        $this->authorizeAdmin();
        if ($user !== '') {
            abort_unless(Domain::where('system_user', $user)->exists(), 404);
        }
        $this->reset('preview', 'error');
        $this->resetErrorBag();
        $this->account = $user;
        try {
            $rep = app(AgentClient::class)->limits($user !== '' ? $user : null);
            $acct = collect($rep['accounts'] ?? [])->firstWhere('user', $user);
            $this->custom = $user === '' || ($acct['custom'] ?? false);
            $this->form = array_merge($this->form, $user === '' ? $rep['defaults'] : ($acct['limits'] ?? []));
        } catch (AgentException $e) {
            report($e);
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
        }
        Flux::modal('limits-edit')->show();
    }

    public function review(): void
    {
        $this->authorizeAdmin();
        abort_unless($this->account !== null, 422);
        $this->validateForm();
        $this->error = null;
        try {
            $this->preview = $this->send(dryRun: true);
        } catch (AgentException $e) {
            report($e);
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
        }
    }

    public function apply(): void
    {
        $this->authorizeAdmin();
        abort_unless($this->account !== null && $this->preview, 422);
        $this->validateForm();
        $this->error = null;
        try {
            $this->send(dryRun: false);
        } catch (AgentException $e) {
            report($e);
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');

            return;
        }
        $limits = array_map('intval', $this->form);
        if ($this->account === '') {
            AuditLogger::record('limits.defaults', null, ['limits' => $limits]);
        } else {
            $owner = Domain::where('system_user', $this->account)->first()?->owner;
            AuditLogger::record('limits.set', $owner, ['user' => $this->account, 'custom' => $this->custom, 'limits' => $this->custom ? $limits : null]);
        }
        Flux::modal('limits-edit')->close();
        Flux::toast(variant: 'success', text: $this->account === '' ? __('Default limits saved') : __('Limits of :u saved', ['u' => $this->account]));
        $this->reset('account', 'preview');
    }

    public function updated(string $name): void
    {
        // any change needs a new preview
        if (str_starts_with($name, 'form') || $name === 'custom') {
            $this->preview = null;
        }
    }

    public function rescan(): void
    {
        $this->authorizeAdmin();
        try {
            app(AgentClient::class)->scanDiskUsage();
            Flux::toast(text: __('Measuring disk use; it shows here when done.'));
        } catch (AgentException $e) {
            report($e);
            Flux::toast(variant: 'danger', text: __('The host agent is not reachable.'));
        }
    }

    private function send(bool $dryRun): array
    {
        $client = app(AgentClient::class);

        return $this->account === ''
            ? $client->setDefaultLimits($this->form, $dryRun)
            : $client->setLimits($this->account, $this->custom, $this->form, $dryRun);
    }

    private function validateForm(): void
    {
        if ($this->account !== '' && ! $this->custom) {
            return;
        }
        $this->validate([
            'form.cpu_percent' => ['required', 'integer', 'min:0', 'max:6400'],
            'form.memory_mb' => ['required', 'integer', 'min:0', 'max:1048576', fn ($a, $v, $fail) => $v > 0 && $v < 64 ? $fail(__('Memory must be 0 (no limit) or at least 64 MB.')) : null],
            'form.tasks' => ['required', 'integer', 'min:0', 'max:1048576', fn ($a, $v, $fail) => $v > 0 && $v < 16 ? $fail(__('Processes must be 0 (no limit) or at least 16.')) : null],
            'form.disk_mb' => ['required', 'integer', 'min:0', 'max:1073741824'],
        ]);
    }

    public function with(): array
    {
        $this->authorizeAdmin();
        $report = null;
        $agentError = null;
        try {
            $report = app(AgentClient::class)->limits();
        } catch (AgentException $e) {
            report($e);
            $agentError = $e->getCode() === 503 ? __('Resource limits are not enabled on the agent (start it with --limits).') : __('The host agent is not reachable.');
        }

        return [
            'report' => $report,
            'agentError' => $agentError,
            'sites' => Domain::with('owner')->orderBy('domain')->get()->groupBy('system_user'),
        ];
    }

    private function authorizeAdmin(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4" wire:poll.15s>
    <flux:heading size="xl">{{ __('Resource limits') }}</flux:heading>
    <flux:text>
        {{ __("Each account's PHP, cron jobs and SSH/SFTP sessions share its CPU, memory and process limits; disk is a quota on the home directory. 0 means no limit. Accounts follow the defaults unless given their own limits.") }}
    </flux:text>

    @if ($agentError)
        <flux:callout variant="warning" icon="exclamation-triangle">{{ $agentError }}</flux:callout>
    @endif

    @if ($report)
        @unless ($report['quota'])
            <flux:callout variant="warning" icon="exclamation-triangle" data-test="quota-note">
                {{ $report['quota_note'] ?? '' }}
                <x-slot name="actions"><flux:button size="sm" wire:click="rescan">{{ __('Measure disk use now') }}</flux:button></x-slot>
            </flux:callout>
        @endunless

        <div class="flex items-center justify-between rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="defaults">
            <div>
                <div class="font-medium">{{ __('Defaults') }}</div>
                <flux:text size="sm">
                    {{ __('CPU :c · memory :m · processes :t · disk :d', [
                        'c' => $report['defaults']['cpu_percent'] ? $report['defaults']['cpu_percent'].'%' : __('no limit'),
                        'm' => $report['defaults']['memory_mb'] ? $report['defaults']['memory_mb'].' MB' : __('no limit'),
                        't' => $report['defaults']['tasks'] ?: __('no limit'),
                        'd' => $report['defaults']['disk_mb'] ? $report['defaults']['disk_mb'].' MB' : __('no limit'),
                    ]) }}
                </flux:text>
            </div>
            <flux:button size="sm" wire:click="edit('')">{{ __('Change defaults') }}</flux:button>
        </div>

        @forelse ($report['accounts'] as $a)
            @php($own = $sites->get($a['user']))
            <div class="space-y-3 rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" wire:key="acct-{{ $a['user'] }}" data-test="limits-account">
                <div class="flex items-center justify-between">
                    <div>
                        <span class="font-mono font-medium">{{ $a['user'] }}</span>
                        <flux:badge size="sm" :color="$a['custom'] ? 'blue' : 'zinc'">{{ $a['custom'] ? __('own limits') : __('defaults') }}</flux:badge>
                        <div class="text-xs text-zinc-500">{{ $own?->first()?->owner?->name ?? '—' }} · {{ $own?->pluck('domain')->join(', ') }}</div>
                    </div>
                    <flux:button size="sm" wire:click="edit('{{ $a['user'] }}')">{{ __('Edit limits') }}</flux:button>
                </div>
                @include('partials.resource-usage', ['account' => $a])
            </div>
        @empty
            <flux:text>{{ __('No accounts yet.') }}</flux:text>
        @endforelse
    @endif

    <flux:modal name="limits-edit" class="max-w-2xl">
        <div class="space-y-4">
            <flux:heading size="lg">{{ $account === '' ? __('Default limits') : __('Limits of :u', ['u' => $account]) }}</flux:heading>
            @if ($account === '')
                <flux:text>{{ __('Applied now to every account that follows the defaults, and to new accounts.') }}</flux:text>
            @else
                <flux:switch wire:model.live="custom" :label="__('Give this account its own limits')" />
            @endif
            @if ($account === '' || $custom)
                <div class="grid grid-cols-2 gap-4">
                    <flux:input type="number" min="0" wire:model.live.debounce.400ms="form.cpu_percent" :label="__('CPU (%)')" :description="__('100 = one core')" />
                    <flux:input type="number" min="0" wire:model.live.debounce.400ms="form.memory_mb" :label="__('Memory (MB)')" />
                    <flux:input type="number" min="0" wire:model.live.debounce.400ms="form.tasks" :label="__('Processes')" />
                    <flux:input type="number" min="0" wire:model.live.debounce.400ms="form.disk_mb" :label="__('Disk (MB)')" />
                </div>
            @endif
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $error }}</pre></flux:callout>
            @endif
            @if ($preview)
                <ol class="list-decimal space-y-1 ps-6 text-sm" data-test="limits-preview">
                    @foreach ($preview['steps'] ?? [] as $step)
                        <li>{{ $step }}</li>
                    @endforeach
                </ol>
                @foreach ($preview['notes'] ?? [] as $note)
                    <flux:text class="text-amber-600">{{ $note }}</flux:text>
                @endforeach
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                @if ($preview)
                    <flux:button variant="primary" wire:click="apply">{{ __('Apply') }}</flux:button>
                @else
                    <flux:button wire:click="review">{{ __('Review changes') }}</flux:button>
                @endif
            </div>
        </div>
    </flux:modal>
</div>
