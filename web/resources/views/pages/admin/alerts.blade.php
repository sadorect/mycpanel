<?php

use App\Models\Alert;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

/**
 * Open alerts (problems the panel noticed and is still seeing) and those
 * resolved lately. Alerts are e-mailed when they open, get worse, as a
 * daily reminder and when they are resolved.
 */
new #[Title('Alerts')] class extends Component {
    public function mount(): void
    {
        $this->authorizeAdmin();
    }

    /** Runs the server checks now instead of waiting for the next five-minute run. */
    public function checkNow(): void
    {
        $this->authorizeAdmin();
        Artisan::call('mycpanel:check-health');
    }

    public function with(): array
    {
        $this->authorizeAdmin();
        $mailer = (string) config('mail.default');

        return [
            'open' => Alert::open()->with('owner')->orderByRaw("case severity when 'critical' then 0 else 1 end")->latest('first_seen_at')->get(),
            'resolved' => Alert::whereNotNull('resolved_at')->with('owner')->latest('resolved_at')->limit(30)->get(),
            'mailOff' => ! config('mycpanel.alerts.mail', true) || in_array($mailer, ['log', 'array'], true),
            'webhook' => (string) config('mycpanel.alerts.webhook_url') !== '',
        ];
    }

    private function authorizeAdmin(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
    }
};
?>

<div class="flex h-full w-full max-w-5xl flex-1 flex-col gap-6" wire:poll.60s>
    <div class="flex items-center justify-between">
        <flux:heading size="xl">{{ __('Alerts') }}</flux:heading>
        <flux:button icon="arrow-path" wire:click="checkNow" wire:loading.attr="disabled">{{ __('Check now') }}</flux:button>
    </div>
    <flux:text>{{ __('The panel checks every five minutes that the agent answers, that filesystems are not filling up, that enabled services are running and that accounts are below their disk limit. Failed certificate renewals and backups are reported as they happen. Admins are e-mailed, and site owners for their own sites and account.') }}</flux:text>

    @if ($mailOff)
        <flux:callout variant="warning" icon="envelope" data-test="mail-off">{{ __('Alerts are not e-mailed: set up a mailer (MAIL_MAILER and MAIL_* in .env) and keep ALERTS_MAIL on.') }}@if ($webhook) {{ __('They still go to the webhook.') }}@endif</flux:callout>
    @endif

    <flux:card class="space-y-3">
        <flux:heading size="lg">{{ __('Open') }}</flux:heading>
        @forelse ($open as $a)
            <div class="flex items-start gap-3 border-b border-zinc-200 pb-3 last:border-0 dark:border-zinc-700" wire:key="open-{{ $a->id }}" data-test="open-alert">
                <flux:badge size="sm" :color="$a->severity === 'critical' ? 'red' : 'amber'">{{ $a->severity === 'critical' ? __('Critical') : __('Warning') }}</flux:badge>
                <div class="min-w-0 flex-1">
                    <div class="font-medium">{{ $a->title }}</div>
                    <flux:text size="sm">{{ $a->message }}</flux:text>
                    <flux:text size="sm" class="mt-1 text-zinc-500">
                        {{ __('Since :t', ['t' => $a->first_seen_at->diffForHumans()]) }} · {{ __('last seen :t', ['t' => $a->last_seen_at->diffForHumans()]) }}
                        @if ($a->owner) · {{ __('owner :u', ['u' => $a->owner->username]) }} @endif
                    </flux:text>
                </div>
            </div>
        @empty
            <flux:text data-test="no-alerts">{{ __('Nothing needs attention.') }}</flux:text>
        @endforelse
    </flux:card>

    @if ($resolved->isNotEmpty())
        <flux:card class="space-y-2">
            <flux:heading size="lg">{{ __('Resolved lately') }}</flux:heading>
            <ul class="text-sm">
                @foreach ($resolved as $a)
                    <li class="py-1" wire:key="res-{{ $a->id }}"><span class="text-zinc-500">{{ $a->resolved_at->toDayDateTimeString() }}</span> — {{ $a->title }} <span class="text-zinc-500">({{ __('lasted :d', ['d' => $a->first_seen_at->diffForHumans($a->resolved_at, true)]) }})</span></li>
                @endforeach
            </ul>
        </flux:card>
    @endif
</div>
