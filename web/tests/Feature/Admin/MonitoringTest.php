<?php

namespace Tests\Feature\Admin;

use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Tests\TestCase;

class MonitoringTest extends TestCase
{
    use RefreshDatabase;

    private function metrics(string $time, int $rx, int $tx, float $cpu = 12.5): array
    {
        return [
            'time' => $time, 'cpu_percent' => $cpu, 'cpu_count' => 4, 'uptime_seconds' => 90061, 'load_avg' => [0.5, 0.6, 0.7],
            'memory' => ['total_kb' => 1000000, 'available_kb' => 250000, 'swap_total_kb' => 0, 'swap_free_kb' => 0],
            'network' => [['name' => 'eth0', 'rx_bytes' => $rx, 'tx_bytes' => $tx]],
        ];
    }

    private function fakeAgent(array ...$metricsSequence): void
    {
        Http::fake([
            'agent/v1/system/metrics' => Http::sequence(array_map(fn ($m) => Http::response($m), $metricsSequence)),
            'agent/v1/system/processes*' => Http::response([
                ['pid' => 42, 'name' => 'nginx', 'uid' => 33, 'state' => 'S', 'threads' => 2, 'rss_kb' => 2048, 'cpu_percent' => 3.2],
            ]),
            'agent/v1/services/details' => Http::response($this->services()),
        ]);
    }

    private function services(): array
    {
        return [
            ['name' => 'nginx', 'active' => 'active', 'sub' => 'running', 'enabled' => 'enabled', 'since' => '2026-01-01T00:00:00Z', 'memory_bytes' => 8_388_608,
                'policy' => ['actions' => ['start', 'stop', 'restart', 'reload'], 'test' => ['nginx', '-t'], 'critical' => true]],
            ['name' => 'redis', 'active' => 'failed', 'sub' => 'failed', 'policy' => ['actions' => ['start', 'stop', 'restart'], 'critical' => false]],
            ['name' => 'ssh', 'active' => 'active', 'policy' => ['actions' => ['reload'], 'critical' => false, 'note' => 'SSH can only be reloaded']],
        ];
    }

    public function test_only_admins_can_open_the_page(): void
    {
        $this->get(route('admin.monitoring'))->assertRedirect(route('login'));
        $this->actingAs(User::factory()->create())->get(route('admin.monitoring'))->assertForbidden();
    }

    public function test_renders_metrics_processes_and_services(): void
    {
        $this->fakeAgent($this->metrics('2026-01-01T00:00:00Z', 0, 0));

        $this->actingAs(User::factory()->admin()->create())->get(route('admin.monitoring'))
            ->assertOk()->assertSee('12.5%')->assertSee('75%')->assertSee('nginx')->assertSee('failed')->assertSee('wire:poll', false)->assertSee('Refreshing every 3 s');
    }

    public function test_network_rates_are_computed_between_polls(): void
    {
        $this->fakeAgent(
            $this->metrics('2026-01-01T00:00:00Z', 1_000_000, 500_000),
            $this->metrics('2026-01-01T00:00:02Z', 1_002_048, 500_000),
        );

        $c = Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.monitoring');
        $this->assertSame(0, $c->get('netRates')['eth0']['rx'], 'first sample has no rate yet');

        $c->call('refresh');
        $this->assertEquals(1024, $c->get('netRates')['eth0']['rx']);   // 2048 bytes / 2s
        $this->assertEquals(0, $c->get('netRates')['eth0']['tx']);
        $c->assertSee('1.0 KB/s');
    }

    public function test_a_counter_reset_never_produces_a_negative_rate(): void
    {
        $this->fakeAgent(
            $this->metrics('2026-01-01T00:00:00Z', 5_000_000, 5_000_000),
            $this->metrics('2026-01-01T00:00:01Z', 100, 100),
        );

        $c = Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.monitoring')->call('refresh');

        $this->assertSame(0, $c->get('netRates')['eth0']['rx']);
    }

    public function test_cpu_history_is_capped(): void
    {
        $this->fakeAgent(...array_fill(0, 3, $this->metrics('2026-01-01T00:00:00Z', 0, 0)));
        $c = Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.monitoring')->call('refresh')->call('refresh');
        $this->assertCount(3, $c->get('cpuHistory'));
    }

    public function test_tampered_sort_value_is_never_forwarded_to_the_agent(): void
    {
        $this->fakeAgent(...array_fill(0, 3, $this->metrics('2026-01-01T00:00:00Z', 0, 0)));

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.monitoring')
            ->set('sort', 'cpu; rm -rf /')->call('refresh')->assertSet('sort', 'cpu');

        Http::assertSent(fn (Request $r) => str_contains($r->url(), '/processes') && ! str_contains($r->url(), 'rm'));
    }

    public function test_sort_choice_is_passed_to_the_agent(): void
    {
        $this->fakeAgent(...array_fill(0, 2, $this->metrics('2026-01-01T00:00:00Z', 0, 0)));

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.monitoring')->set('sort', 'mem');

        Http::assertSent(fn (Request $r) => str_contains($r->url(), 'sort=mem'));
    }

    public function test_shows_an_error_when_the_agent_is_down(): void
    {
        Http::fake(['agent/*' => Http::response(['error' => 'x'], 500)]);

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.monitoring')->assertSee('not reachable');
    }

    public function test_non_admin_cannot_invoke_refresh(): void
    {
        Http::fake();
        Livewire::actingAs(User::factory()->create())->test('pages::admin.monitoring')->assertForbidden();
        Http::assertNothingSent();
    }

    public function test_service_action_is_previewed_and_critical_stops_need_the_name(): void
    {
        $this->fakeAgent($this->metrics('2026-01-01T00:00:00Z', 0, 0), $this->metrics('2026-01-01T00:00:02Z', 0, 0));
        Http::fake(['agent/v1/services/action' => function (Request $r) {
            return $r['dry_run']
                ? Http::response(['status' => 'planned', 'steps' => ['check the configuration (nginx -t)', 'systemctl stop nginx.service'], 'impact' => ['all 3 site(s) will go offline']])
                : Http::response(['status' => 'done', 'active' => 'inactive']);
        }]);

        $c = Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.monitoring')
            ->call('previewService', 'nginx', 'stop')->assertSee('all 3 site(s) will go offline')
            ->call('applyService')->assertHasErrors('svcConfirm');
        Http::assertNotSent(fn (Request $r) => str_ends_with($r->url(), '/services/action') && ! $r['dry_run']);

        $c->set('svcConfirm', 'nginx')->call('applyService')->assertHasNoErrors();
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/services/action') && ! $r['dry_run'] && $r['action'] === 'stop');
        $this->assertSame(1, \App\Models\AuditLog::where('event', 'service.action')->count());
    }

    public function test_failed_restart_shows_the_journal(): void
    {
        $this->fakeAgent($this->metrics('2026-01-01T00:00:00Z', 0, 0));
        Http::fake(['agent/v1/services/action' => function (Request $r) {
            return $r['dry_run']
                ? Http::response(['status' => 'planned', 'steps' => ['systemctl restart nginx.service']])
                : Http::response(['error' => 'nginx is "failed" after restart, expected "active"', 'journal' => ['bind() to 0.0.0.0:80 failed (98: Address already in use)']], 500);
        }]);
        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.monitoring')
            ->call('previewService', 'nginx', 'restart')->call('applyService')
            ->assertSee('Address already in use');
        $this->assertSame(1, \App\Models\AuditLog::where('event', 'service.action_failed')->count());
    }

    public function test_live_mode_uses_pushed_snapshots_and_heartbeats(): void
    {
        config(['broadcasting.default' => 'reverb']);
        $this->fakeAgent(...array_fill(0, 4, $this->metrics('2026-01-01T00:00:04Z', 0, 0)));
        \Illuminate\Support\Facades\Cache::put(\App\Console\Commands\BroadcastMonitoring::LAST_KEY, now()->getTimestamp(), 60);

        $c = Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.monitoring')
            ->assertSee('Live (pushed every few seconds)');
        $this->assertTrue(\Illuminate\Support\Facades\Cache::has(\App\Console\Commands\BroadcastMonitoring::WATCH_KEY));

        $c->call('onSnapshot', ['metrics' => $this->metrics('2026-01-01T00:00:02Z', 0, 0, 77.7), 'processes' => [], 'services' => $this->services()])
            ->assertSee('77.7%');
        $c->call('heartbeat')->assertSet('liveNote', null);

        // pushes stop reaching this page while the publisher still runs
        $c->set('lastPush', now()->getTimestamp() - 30)->call('heartbeat')->assertSee('not reaching this browser');
        // publisher silent too
        \Illuminate\Support\Facades\Cache::forget(\App\Console\Commands\BroadcastMonitoring::LAST_KEY);
        $c->call('heartbeat')->assertSee('not being published');
    }

    public function test_publisher_broadcasts_a_sample(): void
    {
        \Illuminate\Support\Facades\Event::fake([\App\Events\MonitoringSnapshot::class]);
        $this->fakeAgent($this->metrics('2026-01-01T00:00:00Z', 0, 0));
        $this->artisan('mycpanel:broadcast-monitoring', ['--once' => true])->assertSuccessful();
        \Illuminate\Support\Facades\Event::assertDispatched(\App\Events\MonitoringSnapshot::class, fn ($e) => $e->metrics['cpu_percent'] === 12.5 && count($e->services) === 3
            && $e->broadcastOn()->name === 'private-monitoring');
        $this->assertNotNull(\Illuminate\Support\Facades\Cache::get(\App\Console\Commands\BroadcastMonitoring::LAST_KEY));
    }

    public function test_only_admins_may_join_the_monitoring_channel(): void
    {
        $cb = \Illuminate\Support\Facades\Broadcast::getChannels()->get('monitoring');
        $this->assertTrue($cb(User::factory()->admin()->create()));
        $this->assertFalse($cb(User::factory()->create()));
    }
}
