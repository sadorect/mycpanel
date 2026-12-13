<?php

use App\Livewire\Concerns\ExplainsErrors;
use App\Audit\AuditLogger;
use App\Console\Commands\PingHeartbeat;
use App\Models\Alert;
use App\Models\PanelSetting;
use App\Services\Alerts\Telegram;
use Flux\Flux;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

/**
 * Open alerts (problems the panel noticed and is still seeing) and those
 * resolved lately. Alerts are e-mailed when they open, get worse, as a
 * daily reminder and when they are resolved.
 */
new #[Title('Alerts')] class extends Component {
    use ExplainsErrors;

    public string $telegramToken = '';
    public string $telegramChat = '';
    public ?string $telegramResult = null;
    public string $heartbeatUrl = '';

    public function mount(): void
    {
        $this->authorizeAdmin();
        $this->telegramChat = (string) PanelSetting::get('telegram.chat', '');
        $this->heartbeatUrl = (string) PanelSetting::get('heartbeat.url', '');
    }

    // ---- Telegram

    /** Saves the bot (checked with Telegram first; an empty token keeps the saved one) and the admins' group chat. */
    public function saveTelegram(Telegram $tg): void
    {
        $this->authorizeAdmin();
        $this->telegramResult = null;
        $this->telegramToken = trim($this->telegramToken);
        $this->telegramChat = trim($this->telegramChat);
        $this->validate([
            'telegramToken' => [$tg->enabled() ? 'nullable' : 'required', 'regex:/^\d{5,16}:[A-Za-z0-9_-]{30,64}$/'],
            'telegramChat' => ['nullable', 'regex:/^(-?\d{1,20}|@[A-Za-z][A-Za-z0-9_]{4,31})$/'],
        ], ['telegramToken.regex' => __('A bot token looks like 123456789:AA… (from @BotFather).'), 'telegramChat.regex' => __('A chat id (like -1001234567890) or a channel\'s @name.')]);
        if ($this->telegramToken !== '') {
            try {
                $bot = $tg->check($this->telegramToken);
            } catch (RuntimeException $e) {
                $this->addError('telegramToken', $e->getMessage());

                return;
            }
            PanelSetting::put('telegram.token', $this->telegramToken);
            PanelSetting::put('telegram.bot', $bot);
            $this->telegramToken = '';
        }
        PanelSetting::put('telegram.chat', $this->telegramChat);
        AuditLogger::record('alerts.telegram_saved', null, ['bot' => $tg->botName(), 'chat' => $this->telegramChat]);
        Flux::toast(variant: 'success', text: __('Telegram saved. Send a test message to check the chats.'));
    }

    public function testTelegram(Telegram $tg): void
    {
        $this->authorizeAdmin();
        $chats = array_values(array_filter(array_unique([(string) PanelSetting::get('telegram.chat', ''), (string) Auth::user()->telegram_chat_id])));
        if (! $chats) {
            $this->telegramResult = __('No chat to send to: connect your own Telegram (Settings → Notifications) or enter a group chat.');

            return;
        }
        $out = [];
        foreach ($chats as $chat) {
            try {
                $tg->send($chat, '✅ '.Telegram::escape(__('Test message from :p: alerts will arrive here.', ['p' => config('app.name')])));
                $out[] = __(':c: sent', ['c' => $chat]);
            } catch (RuntimeException $e) {
                $out[] = $chat.': '.$e->getMessage();
            }
        }
        $this->telegramResult = implode(' · ', $out);
    }

    public function removeTelegram(): void
    {
        $this->authorizeAdmin();
        foreach (['telegram.token', 'telegram.bot', 'telegram.chat'] as $k) {
            PanelSetting::put($k, null);
        }
        $this->telegramChat = '';
        $this->telegramResult = null;
        AuditLogger::record('alerts.telegram_removed', null, []);
    }

    // ---- outside heartbeat

    public function saveHeartbeat(): void
    {
        $this->authorizeAdmin();
        $this->heartbeatUrl = trim($this->heartbeatUrl);
        $this->validate(['heartbeatUrl' => ['nullable', 'url:https,http', 'max:500']]);
        if ($this->heartbeatUrl !== '') {
            $res = PingHeartbeat::ping($this->heartbeatUrl);
            if (! $res['ok']) {
                $this->addError('heartbeatUrl', __('The ping failed (:e): check the address.', ['e' => $res['error']]));

                return;
            }
            Cache::forever('heartbeat.ping', $res + ['failures' => 0]);
        } else {
            Cache::forget('heartbeat.ping');
            app(\App\Services\Alerts\Alerts::class)->resolve('heartbeat');
        }
        PanelSetting::put('heartbeat.url', $this->heartbeatUrl);
        AuditLogger::record('alerts.heartbeat_saved', null, ['host' => parse_url($this->heartbeatUrl, PHP_URL_HOST)]);
        Flux::toast(variant: 'success', text: $this->heartbeatUrl !== '' ? __('Pinged it: the heartbeat is on.') : __('The heartbeat is off.'));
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
            'bot' => app(Telegram::class)->enabled() ? app(Telegram::class)->botName() : null,
            'connected' => \App\Models\User::whereNotNull('telegram_chat_id')->where('is_active', true)->count(),
            'ping' => Cache::get('heartbeat.ping'),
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
        <x-page-header icon="bell-alert" :title="__('Alerts')" />
        <flux:button icon="arrow-path" wire:click="checkNow" wire:loading.attr="disabled">{{ __('Check now') }}</flux:button>
    </div>
    <flux:text>{{ __('The panel checks every five minutes that the agent answers, that filesystems are not filling up, that enabled services are running and that accounts are below their disk limit. Failed certificate renewals and backups are reported as they happen. Admins are e-mailed, and site owners for their own sites and account.') }}</flux:text>

    @if ($mailOff)
        <flux:callout variant="warning" icon="envelope" data-test="mail-off">{{ __('Alerts are not e-mailed: set up a mailer (MAIL_MAILER and MAIL_* in .env) and keep ALERTS_MAIL on.') }}@if ($webhook) {{ __('They still go to the webhook.') }}@endif</flux:callout>
    @endif

    <flux:card class="space-y-3">
        <flux:heading size="lg">{{ __('Open') }}</flux:heading>
        @forelse ($open as $a)
            <div class="flex flex-col gap-2 border-b border-zinc-200 pb-3 last:border-0 sm:flex-row sm:items-start sm:gap-3 dark:border-zinc-700" wire:key="open-{{ $a->id }}" data-test="open-alert">
                <flux:badge size="sm" class="self-start" :color="$a->severity === 'critical' ? 'red' : 'amber'">{{ $a->severity === 'critical' ? __('Critical') : __('Warning') }}</flux:badge>
                <div class="min-w-0 flex-1">
                    <div class="font-medium">{{ $a->title }}</div>
                    <flux:text size="sm">{{ $a->message }}</flux:text>
                    <flux:text size="sm" class="mt-1 text-zinc-500">
                        {{ __('Since :t', ['t' => $a->first_seen_at->diffForHumans()]) }} · {{ __('last seen :t', ['t' => $a->last_seen_at->diffForHumans()]) }}
                        @if ($a->owner) · {{ __('owner :u', ['u' => $a->owner->username]) }} @endif
                    </flux:text>
                </div>
                @if ($this->aiEnabled())
                    <flux:button size="sm" icon="sparkles" class="self-start" wire:click="explainError('alert', '{{ $a->id }}')" data-test="explain-alert">{{ __('Explain') }}</flux:button>
                @endif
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

    <div class="grid gap-6 lg:grid-cols-2">
        <flux:card class="space-y-3" data-test="telegram">
            <flux:heading size="lg">{{ __('Telegram') }}</flux:heading>
            <flux:text size="sm">{{ __('Alerts are also sent by a Telegram bot: create one with @BotFather and paste its token. Admins get every alert, site owners their own, once they connect the bot under Settings → Notifications. A group chat for the whole team is optional.') }}</flux:text>
            @if ($bot)
                <flux:text size="sm">{{ __('Bot: @:b · :n people connected', ['b' => $bot, 'n' => $connected]) }}</flux:text>
            @endif
            <form wire:submit="saveTelegram" class="space-y-3">
                <flux:input wire:model="telegramToken" type="password" autocomplete="off" :label="__('Bot token')" :placeholder="$bot ? __('saved; enter a new one to replace it') : '123456789:AA…'" />
                <flux:input wire:model="telegramChat" :label="__('Group chat (optional)')" placeholder="-1001234567890" />
                <div class="flex flex-wrap gap-2">
                    <flux:button type="submit" variant="primary">{{ __('Save') }}</flux:button>
                    @if ($bot)
                        <flux:button wire:click="testTelegram">{{ __('Send a test message') }}</flux:button>
                        <flux:button variant="danger" wire:click="removeTelegram" wire:confirm="{{ __('Stop sending alerts to Telegram?') }}">{{ __('Remove') }}</flux:button>
                    @endif
                </div>
            </form>
            @if ($telegramResult)
                <flux:callout icon="paper-airplane" data-test="telegram-result">{{ $telegramResult }}</flux:callout>
            @endif
        </flux:card>

        <flux:card class="space-y-3" data-test="heartbeat">
            <flux:heading size="lg">{{ __('Outside heartbeat') }}</flux:heading>
            <flux:text size="sm">{{ __('A server that is down cannot send its own alert. Create a check at healthchecks.io (or your own Healthchecks) with a 1-minute period and a few minutes\' grace, connect its Telegram or e-mail there, and paste its ping URL: the panel pings it every minute.') }}</flux:text>
            <form wire:submit="saveHeartbeat" class="space-y-3">
                <flux:input wire:model="heartbeatUrl" :label="__('Ping URL')" placeholder="https://hc-ping.com/…" />
                <flux:button type="submit" variant="primary">{{ __('Save') }}</flux:button>
            </form>
            @if ($ping)
                <flux:text size="sm">
                    @if ($ping['ok'])
                        <flux:badge size="sm" color="green">{{ __('OK') }}</flux:badge> {{ __('last ping :t', ['t' => \Illuminate\Support\Carbon::createFromTimestamp($ping['at'])->diffForHumans()]) }}
                    @else
                        <flux:badge size="sm" color="red">{{ __('Failing') }}</flux:badge> {{ __(':n failed ping(s) in a row, last: :e', ['n' => $ping['failures'], 'e' => $ping['error']]) }}
                    @endif
                </flux:text>
            @endif
        </flux:card>
    </div>
    @include('partials.explain-modal')
</div>
