<?php

namespace App\Console\Commands;

use App\Models\Alert;
use App\Models\PanelSetting;
use App\Services\Alerts\Alerts;
use Illuminate\Console\Command;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\Http;
use Throwable;

/**
 * Pings the outside heartbeat URL (healthchecks.io or a self-hosted
 * Healthchecks) every minute. When the pings stop, because the server,
 * the panel or its scheduler is down, the heartbeat service raises the
 * alarm from outside. Pings that keep failing here become an alert.
 */
class PingHeartbeat extends Command
{
    protected $signature = 'mycpanel:heartbeat';

    protected $description = 'Ping the outside heartbeat URL';

    /** Failed pings in a row before the panel raises an alert. */
    public const FAILURES = 10;

    public function handle(Alerts $alerts): int
    {
        $url = (string) PanelSetting::get('heartbeat.url', '');
        if ($url === '') {
            return self::SUCCESS;
        }
        $result = self::ping($url);
        $failures = $result['ok'] ? 0 : (int) (Cache::get('heartbeat.ping')['failures'] ?? 0) + 1;
        Cache::forever('heartbeat.ping', $result + ['failures' => $failures]);
        if ($result['ok']) {
            $alerts->resolve('heartbeat');
        } elseif ($failures >= self::FAILURES) {
            $alerts->raise('heartbeat', 'heartbeat', Alert::WARNING, __('The outside heartbeat cannot be reached'),
                __('The panel could not ping :h for :n minutes (:e): if the server goes down now, nobody is told.', [
                    'h' => parse_url($url, PHP_URL_HOST), 'n' => $failures, 'e' => $result['error']]));
        }

        return self::SUCCESS;
    }

    /** @return array{at: int, ok: bool, error: string|null} */
    public static function ping(string $url): array
    {
        try {
            $res = Http::timeout(10)->retry(2, 2000, throw: false)->withUserAgent('mycpanel-heartbeat')->get($url);
            $error = $res->successful() ? null : 'HTTP '.$res->status();
        } catch (Throwable $e) {
            $error = mb_substr($e->getMessage(), 0, 200);
        }

        return ['at' => now()->timestamp, 'ok' => $error === null, 'error' => $error];
    }
}
