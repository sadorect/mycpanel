<?php

namespace App\Events;

use Illuminate\Broadcasting\PrivateChannel;
use Illuminate\Contracts\Broadcasting\ShouldBroadcastNow;

/**
 * One monitoring sample pushed to admins watching the monitoring page
 * (private channel, admins only: routes/channels.php).
 */
class MonitoringSnapshot implements ShouldBroadcastNow
{
    public function __construct(public array $metrics, public array $processes, public array $services)
    {
    }

    public function broadcastOn(): PrivateChannel
    {
        return new PrivateChannel('monitoring');
    }

    public function broadcastAs(): string
    {
        return 'snapshot';
    }
}
