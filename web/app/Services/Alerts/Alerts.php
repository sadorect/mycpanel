<?php

namespace App\Services\Alerts;

use App\Audit\AuditLogger;
use App\Enums\Role;
use App\Models\Alert;
use App\Models\PanelSetting;
use App\Models\User;
use App\Notifications\AlertNotification;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Notification;
use Throwable;

/**
 * Opens, refreshes and resolves alerts, and tells people: active admins
 * always, the owner too when the alert is about their site or account.
 * Each alert is sent when it opens, when it gets worse, as a reminder while
 * it stays open (mycpanel.alerts.remind_hours) and when it is resolved.
 * The same events go to the webhook, if one is configured.
 */
class Alerts
{
    public function raise(string $key, string $kind, string $severity, string $title, string $message, ?User $owner = null): Alert
    {
        $now = now();
        $alert = Alert::open()->where('key', $key)->first();
        if (! $alert) {
            $alert = Alert::create(['key' => $key, 'kind' => $kind, 'severity' => $severity, 'title' => $title, 'message' => mb_substr($message, 0, 4000),
                'owner_id' => $owner?->id, 'first_seen_at' => $now, 'last_seen_at' => $now]);
            AuditLogger::record('alert.raised', $owner, ['key' => $key, 'severity' => $severity, 'title' => $title]);
            $this->send($alert, 'raised');

            return $alert;
        }
        $worse = $alert->severity === Alert::WARNING && $severity === Alert::CRITICAL;
        $alert->fill(['severity' => $severity, 'title' => $title, 'message' => mb_substr($message, 0, 4000), 'owner_id' => $owner?->id, 'last_seen_at' => $now])->save();
        $remind = (int) config('mycpanel.alerts.remind_hours', 24);
        if ($worse) {
            $this->send($alert, 'escalated');
        } elseif ($remind > 0 && $alert->notified_at && $alert->notified_at->lte($now->copy()->subHours($remind))) {
            $this->send($alert, 'reminder');
        }

        return $alert;
    }

    public function resolve(string $key): void
    {
        foreach (Alert::open()->where('key', $key)->get() as $alert) {
            $alert->forceFill(['resolved_at' => now()])->save();
            AuditLogger::record('alert.resolved', $alert->owner, ['key' => $key, 'title' => $alert->title]);
            $this->send($alert, 'resolved');
        }
    }

    /**
     * Resolves the open alerts of one check (keys starting with $prefix)
     * whose keys were not raised in this run.
     *
     * @param  list<string>  $seen
     */
    public function resolveOthers(string $prefix, array $seen): void
    {
        $open = Alert::open()->where('key', 'like', str_replace(['%', '_'], ['\%', '\_'], $prefix).'%')->pluck('key')->unique();
        foreach ($open->diff($seen) as $key) {
            $this->resolve($key);
        }
    }

    /** @param 'raised'|'escalated'|'reminder'|'resolved' $event */
    private function send(Alert $alert, string $event): void
    {
        $alert->forceFill(['notified_at' => now()])->save();
        if (config('mycpanel.alerts.mail', true)) {
            $to = User::where('role', Role::Admin)->where('is_active', true)->get();
            if ($alert->owner && $alert->owner->is_active && ! $to->contains('id', $alert->owner->id)) {
                $to->push($alert->owner);
            }
            try {
                Notification::send($to, new AlertNotification($alert, $event));
            } catch (Throwable $e) {
                report($e);
            }
        }
        $this->webhook($alert, $event);
        $this->telegram($alert, $event);
    }

    /**
     * The chats an alert goes to: the admins' group chat, every active
     * admin who connected Telegram, and the owner when they did.
     *
     * @return list<string>
     */
    public static function telegramChats(Alert $alert): array
    {
        $chats = User::where('role', Role::Admin)->where('is_active', true)->whereNotNull('telegram_chat_id')->pluck('telegram_chat_id')->all();
        if ($alert->owner && $alert->owner->is_active && $alert->owner->telegram_chat_id) {
            $chats[] = $alert->owner->telegram_chat_id;
        }
        if ($group = (string) PanelSetting::get('telegram.chat', '')) {
            $chats[] = $group;
        }

        return array_values(array_unique($chats));
    }

    private function telegram(Alert $alert, string $event): void
    {
        $tg = app(Telegram::class);
        if (! $tg->enabled()) {
            return;
        }
        $icon = match (true) {
            $event === 'resolved' => '✅',
            $alert->severity === Alert::CRITICAL => '🔴',
            default => '🟠',
        };
        $label = match ($event) {
            'resolved' => __('Resolved'),
            'reminder' => __('Still open'),
            default => $alert->severity === Alert::CRITICAL ? __('Critical') : __('Warning'),
        };
        $text = $icon.' <b>'.Telegram::escape($label.': '.$alert->title).'</b>';
        if ($event !== 'resolved') {
            $text .= "\n".Telegram::escape(mb_substr($alert->message, 0, 3000));
        }
        $text .= "\n<i>".Telegram::escape(config('app.name').' · '.parse_url((string) config('app.url'), PHP_URL_HOST)).'</i>';
        foreach (self::telegramChats($alert) as $chat) {
            try {
                $tg->send($chat, $text);
            } catch (Throwable $e) {
                report($e);
            }
        }
    }

    private function webhook(Alert $alert, string $event): void
    {
        $url = (string) config('mycpanel.alerts.webhook_url');
        if ($url === '') {
            return;
        }
        $body = json_encode([
            'event' => 'alert.'.$event,
            'alert' => ['id' => $alert->id, 'key' => $alert->key, 'kind' => $alert->kind, 'severity' => $alert->severity, 'title' => $alert->title,
                'message' => $alert->message, 'owner' => $alert->owner?->username, 'first_seen_at' => $alert->first_seen_at?->toIso8601String(),
                'resolved_at' => $alert->resolved_at?->toIso8601String()],
            'panel' => config('app.url'),
        ], JSON_UNESCAPED_SLASHES);
        $headers = [];
        if ($secret = (string) config('mycpanel.alerts.webhook_secret')) {
            $headers['X-Mycpanel-Signature'] = 'sha256='.hash_hmac('sha256', $body, $secret);
        }
        try {
            Http::timeout(5)->withHeaders($headers)->withBody($body, 'application/json')->post($url)->throw();
        } catch (Throwable $e) {
            report($e);
        }
    }
}
