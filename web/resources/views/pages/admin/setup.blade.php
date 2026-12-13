<?php

use App\Audit\AuditLogger;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use App\Services\Setup\SetupChecks;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

/** What is left to do after installing, and whether everything runs. */
new #[Title('Setup')] class extends Component {
    public ?string $error = null;

    public function getCertificate(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
        $this->error = null;
        try {
            app(AgentClient::class)->panelCertificate();
        } catch (AgentException $e) {
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');

            return;
        }
        AuditLogger::record('panel.certificate', null, []);
        Flux::toast(variant: 'success', text: __('The panel now uses a Let\'s Encrypt certificate. Reload the page.'));
    }

    public function with(): array
    {
        try {
            $checks = app(SetupChecks::class)->run();
        } catch (AgentException $e) {
            report($e);
            $checks = [['key' => 'agent', 'title' => __('Host agent'), 'status' => SetupChecks::FAIL, 'detail' => $e->getMessage(), 'fix' => null]];
        }
        $counts = collect($checks)->countBy('status');

        return ['checks' => $checks, 'counts' => $counts];
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4" wire:poll.60s>
    <div class="flex items-center justify-between">
        <x-page-header icon="clipboard-document-check" :title="__('Setup')" />
        <flux:button size="sm" icon="arrow-path" wire:click="$refresh">{{ __('Check again') }}</flux:button>
    </div>
    <flux:text>
        @if (($counts['fail'] ?? 0) > 0)
            {{ trans_choice(':n problem needs fixing.|:n problems need fixing.', $counts['fail'], ['n' => $counts['fail']]) }}
        @elseif (($counts['warn'] ?? 0) > 0)
            {{ trans_choice('Everything runs; :n thing is left to do.|Everything runs; :n things are left to do.', $counts['warn'], ['n' => $counts['warn']]) }}
        @else
            {{ __('Everything is set up.') }}
        @endif
        {{ __('Panel :v.', ['v' => config('mycpanel.version')]) }}
    </flux:text>
    @if ($error)
        <flux:callout variant="danger" icon="exclamation-triangle">{{ $error }}</flux:callout>
    @endif

    <div class="divide-y divide-zinc-200 rounded-lg border border-zinc-200 dark:divide-zinc-700 dark:border-zinc-700">
        @foreach ($checks as $c)
            <div class="flex gap-3 p-4" data-test="check-{{ $c['key'] }}" data-status="{{ $c['status'] }}">
                @switch($c['status'])
                    @case('ok') <flux:icon.check-circle class="size-5 shrink-0 text-green-600" /> @break
                    @case('warn') <flux:icon.exclamation-triangle class="size-5 shrink-0 text-amber-500" /> @break
                    @case('fail') <flux:icon.x-circle class="size-5 shrink-0 text-red-600" /> @break
                    @default <flux:icon.minus-circle class="size-5 shrink-0 text-zinc-400" />
                @endswitch
                <div class="min-w-0 flex-1">
                    <div class="font-medium">{{ $c['title'] }}</div>
                    <flux:text size="sm">{{ $c['detail'] }}</flux:text>
                    @if ($c['fix'] && in_array($c['status'], ['warn', 'fail'], true))
                        <flux:text size="sm" class="mt-1 font-mono text-xs">{{ $c['fix'] }}</flux:text>
                    @endif
                </div>
                @if ($c['key'] === 'panel' && $c['status'] === 'warn' && str_contains($c['detail'], 'Let\'s Encrypt'))
                    <flux:button size="sm" wire:click="getCertificate">{{ __('Get certificate now') }}</flux:button>
                @endif
            </div>
        @endforeach
    </div>
</div>
