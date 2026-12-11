<?php

namespace App\Jobs;

use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Illuminate\Support\Facades\Cache;

/** Proves a queue worker is running: the setup page reads when it last ran. */
class Heartbeat implements ShouldQueue
{
    use Queueable;

    public int $tries = 1;

    public function __construct(public string $worker) {}

    public function handle(): void
    {
        Cache::put('heartbeat.queue.'.$this->worker, now()->timestamp, 86400);
    }
}
