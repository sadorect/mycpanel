<?php

namespace App\Services\Alerts;

use App\Models\PanelSetting;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\Http;
use RuntimeException;
use Throwable;

/**
 * The panel's Telegram bot (Bot API over HTTPS). The token is a secret: it
 * is stored encrypted and removed from every error message, since it is
 * part of each request's address.
 */
class Telegram
{
    public const API = 'https://api.telegram.org';

    public function token(): string
    {
        return (string) PanelSetting::get('telegram.token', '');
    }

    public function enabled(): bool
    {
        return $this->token() !== '';
    }

    /** The bot's user name (for t.me links), saved with the token. */
    public function botName(): string
    {
        return (string) PanelSetting::get('telegram.bot', '');
    }

    /**
     * Calls a Bot API method; returns its result or throws with Telegram's
     * own description.
     */
    public function call(string $method, array $params = [], ?string $token = null): mixed
    {
        $token ??= $this->token();
        if ($token === '') {
            throw new RuntimeException(__('Telegram is not set up.'));
        }
        try {
            $res = Http::timeout(10)->asJson()->post(self::API.'/bot'.$token.'/'.$method, (object) $params);
        } catch (Throwable $e) {
            throw new RuntimeException(__('Telegram could not be reached: :e', ['e' => str_replace($token, '…', $e->getMessage())]));
        }
        $json = $res->json();
        if (! is_array($json) || ! ($json['ok'] ?? false)) {
            $why = is_array($json) ? (string) ($json['description'] ?? '') : '';

            throw new RuntimeException(__('Telegram refused: :e', ['e' => $why !== '' ? $why : 'HTTP '.$res->status()]));
        }

        return $json['result'] ?? null;
    }

    /** Checks a token; returns the bot's user name. */
    public function check(string $token): string
    {
        return (string) ($this->call('getMe', [], $token)['username'] ?? '');
    }

    public function send(string $chatId, string $html): void
    {
        $this->call('sendMessage', ['chat_id' => $chatId, 'text' => $html, 'parse_mode' => 'HTML', 'disable_web_page_preview' => true]);
    }

    /**
     * The chat that sent "/start CODE" to the bot lately, or null. Updates
     * read are confirmed, so they are not read again.
     */
    public function findStart(string $code): ?string
    {
        $offset = (int) Cache::get('telegram.offset', 0);
        $updates = $this->call('getUpdates', array_filter(['offset' => $offset ?: null, 'timeout' => 0, 'allowed_updates' => ['message']]));
        $found = null;
        foreach ($updates ?? [] as $u) {
            Cache::forever('telegram.offset', max($offset, (int) $u['update_id'] + 1));
            $msg = $u['message'] ?? [];
            if (trim((string) ($msg['text'] ?? '')) === '/start '.$code && isset($msg['chat']['id'])) {
                $found = (string) $msg['chat']['id'];
            } elseif (preg_match('#^/start [A-Za-z0-9]{24}$#', trim((string) ($msg['text'] ?? ''))) && isset($msg['chat']['id'])) {
                // someone else's code, read before they asked: keep it for them
                Cache::put('telegram.start.'.substr(trim($msg['text']), 7), (string) $msg['chat']['id'], 900);
            }
        }

        return $found ?? Cache::pull('telegram.start.'.$code);
    }

    public static function escape(string $s): string
    {
        // Telegram's HTML knows &lt; &gt; &amp; &quot; only
        return str_replace(['&', '<', '>'], ['&amp;', '&lt;', '&gt;'], $s);
    }
}
