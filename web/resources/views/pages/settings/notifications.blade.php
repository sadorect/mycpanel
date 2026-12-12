<?php

use App\Audit\AuditLogger;
use App\Services\Alerts\Telegram;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Str;
use Livewire\Attributes\Title;
use Livewire\Component;

/**
 * Where a person's alerts go: e-mail always, Telegram once they connect
 * the panel's bot (they send it /start CODE through a t.me link, and the
 * panel finds their chat by that code).
 */
new #[Title('Notifications')] class extends Component {
    public ?string $code = null;
    public ?string $message = null;

    private function cacheKey(): string
    {
        return 'telegram.connect.'.Auth::id();
    }

    public function mount(): void
    {
        $this->code = Cache::get($this->cacheKey());
    }

    public function connect(Telegram $tg): void
    {
        abort_unless($tg->enabled(), 404);
        $this->code = Str::random(24);
        Cache::put($this->cacheKey(), $this->code, 900);
        $this->message = null;
    }

    /** Looks for the /start message; called after the person sent it (and polled while waiting). */
    public function check(Telegram $tg): void
    {
        if (! $this->code || $this->code !== Cache::get($this->cacheKey())) {
            $this->code = null;

            return;
        }
        try {
            $chat = $tg->findStart($this->code);
        } catch (RuntimeException $e) {
            $this->message = $e->getMessage();

            return;
        }
        if (! $chat) {
            return;
        }
        $user = Auth::user();
        $user->forceFill(['telegram_chat_id' => $chat])->save();
        Cache::forget($this->cacheKey());
        $this->code = null;
        AuditLogger::record('notifications.telegram_connected', $user, []);
        try {
            $tg->send($chat, '✅ '.Telegram::escape(__('Connected: :p sends your alerts here.', ['p' => config('app.name')])));
        } catch (RuntimeException $e) {
            report($e);
        }
        $this->message = __('Connected.');
    }

    public function test(Telegram $tg): void
    {
        $chat = (string) Auth::user()->telegram_chat_id;
        abort_unless($chat !== '' && $tg->enabled(), 404);
        try {
            $tg->send($chat, '✅ '.Telegram::escape(__('Test message from :p.', ['p' => config('app.name')])));
            $this->message = __('Sent.');
        } catch (RuntimeException $e) {
            $this->message = $e->getMessage();
        }
    }

    public function disconnect(): void
    {
        Auth::user()->forceFill(['telegram_chat_id' => null])->save();
        AuditLogger::record('notifications.telegram_disconnected', Auth::user(), []);
        $this->message = null;
    }

    public function with(): array
    {
        $tg = app(Telegram::class);

        return ['enabled' => $tg->enabled(), 'bot' => $tg->botName(), 'chat' => Auth::user()->telegram_chat_id];
    }
}; ?>

<section class="w-full">
    @include('partials.settings-heading')

    <flux:heading level="2" class="sr-only">{{ __('Notifications') }}</flux:heading>

    <x-pages::settings.layout :heading="__('Notifications')" :subheading="__('Alerts about your sites are e-mailed to :e. You can get them on Telegram too.', ['e' => auth()->user()->email])">
        <div class="space-y-4" @if ($code) wire:poll.4s="check" @endif>
            @if (! $enabled)
                <flux:text>{{ __('Telegram is not set up on this server.') }}</flux:text>
            @elseif ($chat)
                <flux:callout icon="check-circle" variant="success" data-test="telegram-connected">{{ __('Telegram is connected: alerts arrive from @:b.', ['b' => $bot]) }}</flux:callout>
                <div class="flex gap-2">
                    <flux:button wire:click="test">{{ __('Send a test message') }}</flux:button>
                    <flux:button variant="danger" wire:click="disconnect">{{ __('Disconnect') }}</flux:button>
                </div>
            @elseif ($code)
                <flux:text>{{ __('Open the bot in Telegram and press Start. This page notices it by itself (the link works for 15 minutes).') }}</flux:text>
                <flux:button variant="primary" icon="paper-airplane" :href="'https://t.me/'.$bot.'?start='.$code" target="_blank" data-test="telegram-link">{{ __('Open @:b', ['b' => $bot]) }}</flux:button>
                <flux:text size="sm">{{ __('Or send the bot: /start :c', ['c' => $code]) }}</flux:text>
            @else
                <flux:button variant="primary" icon="paper-airplane" wire:click="connect">{{ __('Connect Telegram') }}</flux:button>
            @endif
            @if ($message)
                <flux:text data-test="notification-message">{{ $message }}</flux:text>
            @endif
        </div>
    </x-pages::settings.layout>
</section>
