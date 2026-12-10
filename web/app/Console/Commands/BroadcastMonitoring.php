<?php

namespace App\Console\Commands;

use App\Events\MonitoringSnapshot;
use App\Services\Agent\AgentClient;
use Illuminate\Console\Command;
use Illuminate\Support\Facades\Cache;
use Throwable;

/**
 * Long-running publisher for live monitoring: every --interval seconds it
 * reads the agent once and pushes the sample to everyone watching. It only
 * works while someone is watching (the page keeps a heartbeat key fresh),
 * so an idle panel costs nothing. Run it under a supervisor next to
 * `reverb:start` (see the README).
 */
class BroadcastMonitoring extends Command
{
    public const WATCH_KEY = 'monitoring.watching';

    public const LAST_KEY = 'monitoring.last_broadcast';

    /** Reverb's HTTP API refuses bigger requests by default (max_request_size). */
    private const MAX_BYTES = 9500;

    protected $signature = 'mycpanel:broadcast-monitoring {--interval=2 : seconds between samples} {--once : publish one sample and exit}';

    protected $description = 'Push live monitoring samples to the monitoring page over Reverb';

    public function handle(AgentClient $agent): int
    {
        $interval = max(1, (int) $this->option('interval'));
        do {
            if ($this->option('once') || Cache::has(self::WATCH_KEY)) {
                try {
                    $this->publish($agent);
                } catch (Throwable $e) {
                    report($e);
                    $this->error($e->getMessage());
                }
            }
            if (! $this->option('once')) {
                sleep($interval);
            }
        } while (! $this->option('once'));

        return self::SUCCESS;
    }

    private function publish(AgentClient $agent): void
    {
        $metrics = $agent->metrics();
        $services = $agent->serviceDetails();
        $procs = $agent->processes('cpu', 15);
        // keep within the broadcast size limit: fewer processes before anything else
        while (count($procs) > 5 && strlen(json_encode([$metrics, $procs, $services])) > self::MAX_BYTES) {
            array_pop($procs);
        }
        broadcast(new MonitoringSnapshot($metrics, $procs, $services));
        Cache::put(self::LAST_KEY, now()->getTimestamp(), 120);
    }
}
