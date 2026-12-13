<?php

use App\Audit\AuditLogger;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

/**
 * Updates of the panel and the agent from signed releases. The agent checks
 * daily; "Update now" makes it download and check the release and start the
 * installer, which backs up, upgrades and rolls back if the result does not
 * work. The page polls while that runs (the panel restarts on the way).
 */
new #[Title('Updates')] class extends Component {
    public bool $available = true;
    public ?string $loadError = null;
    public ?array $status = null;
    public bool $auto = false;
    public string $channel = 'stable';
    public ?string $error = null;

    public function mount(): void
    {
        $this->authorizeAdmin();
        $this->load(true);
    }

    private function load(bool $fill): void
    {
        try {
            $this->status = app(AgentClient::class)->updateStatus();
            $this->loadError = null;
        } catch (AgentException $e) {
            $this->available = $e->getCode() !== 503;
            // while the agent restarts during an update it is briefly unreachable
            $this->loadError = $this->available ? __('The host agent is not reachable (it restarts during an update).') : null;

            return;
        }
        if ($fill) {
            $this->auto = (bool) $this->status['settings']['auto'];
            $this->channel = $this->status['settings']['channel'];
        }
    }

    public function refreshStatus(): void
    {
        $this->authorizeAdmin();
        $this->load(false);
    }

    public function check(): void
    {
        $this->authorizeAdmin();
        $this->error = null;
        try {
            $this->status = app(AgentClient::class)->checkForUpdate();
        } catch (AgentException $e) {
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
        }
    }

    public function saveSettings(): void
    {
        $this->authorizeAdmin();
        $this->validate(['channel' => 'required|in:stable,beta']);
        $this->error = null;
        try {
            app(AgentClient::class)->setUpdateSettings($this->auto, $this->channel);
        } catch (AgentException $e) {
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');

            return;
        }
        AuditLogger::record('update.settings', null, ['auto' => $this->auto, 'channel' => $this->channel]);
        Flux::toast(variant: 'success', text: __('Update settings saved.'));
        $this->check();
    }

    public function installUpdate(): void
    {
        $this->authorizeAdmin();
        $this->error = null;
        $version = $this->status['latest']['version'] ?? null;
        if (! ($this->status['available'] ?? false) || ! $version) {
            return;
        }
        try {
            app(AgentClient::class)->applyUpdate($version);
        } catch (AgentException $e) {
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');

            return;
        }
        AuditLogger::record('update.apply', null, ['from' => $this->status['current'], 'to' => $version]);
        Flux::toast(text: __('Updating to :v. The panel restarts on the way: this page follows it.', ['v' => $version]));
        $this->load(false);
    }

    public function running(): bool
    {
        return in_array($this->status['last']['state'] ?? '', ['started', 'running'], true);
    }

    private function authorizeAdmin(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-6" @if ($this->running() || $loadError) wire:poll.5s="refreshStatus" @endif>
    <x-page-header icon="arrow-up-circle" :title="__('Updates')" />

    @if (! $available)
        <flux:callout icon="information-circle">{{ __('Updates are not enabled on this agent (--updates). Update by running install.sh again.') }}</flux:callout>
    @elseif ($loadError && ! $status)
        <flux:callout variant="danger" icon="exclamation-triangle">{{ $loadError }}</flux:callout>
    @else
        @if ($error)
            <flux:callout variant="danger" icon="exclamation-triangle">{{ $error }}</flux:callout>
        @endif
        @if ($loadError)
            <flux:callout variant="warning" icon="arrow-path">{{ $loadError }}</flux:callout>
        @endif

        <div class="rounded-lg border border-zinc-200 p-4 dark:border-zinc-700" data-test="update-status">
            <div class="flex flex-wrap items-start justify-between gap-4">
                <div>
                    <flux:text>{{ __('Installed') }}</flux:text>
                    <div class="text-2xl font-semibold">{{ $status['current'] }}</div>
                    <flux:text size="sm">{{ __('Panel :v', ['v' => config('mycpanel.version')]) }}</flux:text>
                </div>
                <div class="text-right">
                    @if ($status['available'] ?? false)
                        <flux:badge color="amber">{{ __(':v is available', ['v' => $status['latest']['version']]) }}</flux:badge>
                    @elseif (! empty($status['checked_at']) && empty($status['check_error']))
                        <flux:badge color="green">{{ __('Up to date') }}</flux:badge>
                    @endif
                    <flux:text size="sm" class="mt-1">
                        @if (! empty($status['checked_at']))
                            {{ __('Checked :t', ['t' => \Illuminate\Support\Carbon::parse($status['checked_at'])->diffForHumans()]) }}
                        @else
                            {{ __('Not checked yet') }}
                        @endif
                    </flux:text>
                    <flux:button size="sm" class="mt-2" icon="arrow-path" wire:click="check" :disabled="$this->running()">{{ __('Check now') }}</flux:button>
                </div>
            </div>
            @if (! empty($status['check_error']))
                <flux:callout variant="warning" class="mt-3" icon="exclamation-triangle">{{ __('The last check failed: :e', ['e' => $status['check_error']]) }}</flux:callout>
            @endif

            @if (($status['available'] ?? false) && ! $this->running())
                <div class="mt-4 border-t border-zinc-200 pt-4 dark:border-zinc-700">
                    <div class="font-medium">
                        {{ __('mycpanel :v', ['v' => $status['latest']['version']]) }}
                        @if ($status['latest']['prerelease'] ?? false) <flux:badge size="sm" color="purple">{{ __('beta') }}</flux:badge> @endif
                    </div>
                    @if (! empty($status['latest']['notes']))
                        <pre class="mt-2 max-h-64 overflow-auto whitespace-pre-wrap text-sm text-zinc-600 dark:text-zinc-300">{{ $status['latest']['notes'] }}</pre>
                    @endif
                    @if (! empty($status['latest']['url']))
                        <flux:link href="{{ $status['latest']['url'] }}" target="_blank" class="text-sm">{{ __('Release page') }}</flux:link>
                    @endif
                    <flux:text size="sm" class="mt-3">{{ __('The update backs up the panel\'s database, settings and the agent, installs the release, and goes back to the installed version by itself if the result does not work. Sites keep running; the panel is unavailable for a minute or two.') }}</flux:text>
                    <flux:button variant="primary" class="mt-3" wire:click="installUpdate" wire:confirm="{{ __('Update to :v now?', ['v' => $status['latest']['version']]) }}">{{ __('Update now') }}</flux:button>
                </div>
            @endif
        </div>

        @if (! empty($status['last']))
            @php($last = $status['last'])
            <div class="rounded-lg border border-zinc-200 p-4 dark:border-zinc-700" data-test="update-last" data-state="{{ $last['state'] }}">
                <flux:heading size="lg">{{ $this->running() ? __('Updating') : __('Last update') }}</flux:heading>
                <div class="mt-2 flex items-center gap-2">
                    @switch($last['state'])
                        @case('done') <flux:badge color="green">{{ __('done') }}</flux:badge> @break
                        @case('rolled-back') <flux:badge color="amber">{{ __('rolled back') }}</flux:badge> @break
                        @case('failed') <flux:badge color="red">{{ __('failed') }}</flux:badge> @break
                        @default <flux:badge color="blue" icon="arrow-path">{{ __('running') }}</flux:badge>
                    @endswitch
                    <span>{{ $last['from'] ?: '?' }} → {{ $last['to'] }}</span>
                    <flux:text size="sm">{{ \Illuminate\Support\Carbon::parse($last['started'])->diffForHumans() }}</flux:text>
                </div>
                @if (! empty($last['message']))
                    <flux:text size="sm" class="mt-1">{{ $last['message'] }}</flux:text>
                @endif
                @if (in_array($last['state'], ['failed', 'rolled-back'], true))
                    <flux:text size="sm" class="mt-1 font-mono text-xs">{{ __('Details: :log', ['log' => $status['log']]) }}</flux:text>
                @endif
            </div>
        @endif

        <form wire:submit="saveSettings" class="flex flex-col gap-4 rounded-lg border border-zinc-200 p-4 dark:border-zinc-700">
            <flux:heading size="lg">{{ __('Settings') }}</flux:heading>
            <flux:switch wire:model="auto" :label="__('Install updates automatically')" :description="__('The agent checks once a day. A release whose update was rolled back is not retried by itself.')" />
            <flux:radio.group wire:model="channel" :label="__('Channel')">
                <flux:radio value="stable" :label="__('Stable')" :description="__('Tested releases.')" />
                <flux:radio value="beta" :label="__('Beta')" :description="__('Pre-releases as well: new features sooner, less tested.')" />
            </flux:radio.group>
            <div><flux:button type="submit" size="sm">{{ __('Save') }}</flux:button></div>
        </form>
    @endif
</div>
