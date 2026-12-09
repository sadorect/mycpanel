<?php

namespace Tests\Feature;

use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Support\Facades\Http;
use Tests\TestCase;

class DashboardAgentTest extends TestCase
{
    use RefreshDatabase;

    private function info(): array
    {
        return [
            'hostname' => 'box1', 'os' => 'Test Linux', 'kernel' => '6.1', 'cpu_count' => 4,
            'uptime_seconds' => 90061, 'load_avg' => [0.1, 0.2, 0.3],
            'memory' => ['total_kb' => 2097152, 'available_kb' => 1048576, 'swap_total_kb' => 0, 'swap_free_kb' => 0],
            'disks' => [['mount' => '/', 'total_bytes' => 107374182400, 'free_bytes' => 53687091200]],
        ];
    }

    public function test_admin_sees_host_info_from_the_agent(): void
    {
        Http::fake(['agent/v1/system/info' => Http::response($this->info())]);

        $this->actingAs(User::factory()->admin()->create())->get(route('dashboard'))
            ->assertOk()->assertSee('box1')->assertSee('1d 1h 1m')->assertSee('50.0 GB free of 100.0 GB');
    }

    public function test_regular_users_never_trigger_an_agent_call(): void
    {
        Http::fake();

        $this->actingAs(User::factory()->create())->get(route('dashboard'))
            ->assertOk()->assertDontSee('Host overview');

        Http::assertNothingSent();
    }

    public function test_admin_sees_an_error_when_the_agent_is_unavailable(): void
    {
        Http::fake(['agent/*' => Http::response(['error' => 'forbidden'], 403)]);

        $this->actingAs(User::factory()->admin()->create())->get(route('dashboard'))
            ->assertOk()->assertSee('not reachable');
    }
}
