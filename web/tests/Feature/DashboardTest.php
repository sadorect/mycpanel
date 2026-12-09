<?php

namespace Tests\Feature;

use Illuminate\Support\Facades\Http;
use Tests\TestCase;

class DashboardTest extends TestCase
{
    public function test_dashboard_renders_agent_info(): void
    {
        Http::fake(['agent/v1/system/info' => Http::response([
            'hostname' => 'box1', 'os' => 'Test Linux', 'kernel' => '6.1', 'cpu_count' => 4,
            'uptime_seconds' => 90061, 'load_avg' => [0.1, 0.2, 0.3],
            'memory' => ['total_kb' => 2097152, 'available_kb' => 1048576, 'swap_total_kb' => 0, 'swap_free_kb' => 0],
            'disks' => [['mount' => '/', 'total_bytes' => 107374182400, 'free_bytes' => 53687091200]],
        ])]);

        $this->get('/')->assertOk()->assertSee('box1')->assertSee('1d 1h 1m')->assertSee('50.0 GB free of 100.0 GB');
    }

    public function test_dashboard_shows_error_when_agent_is_down(): void
    {
        Http::fake(['agent/*' => Http::response(['error' => 'forbidden'], 403)]);

        $this->get('/')->assertOk()->assertSee('not reachable');
    }
}
