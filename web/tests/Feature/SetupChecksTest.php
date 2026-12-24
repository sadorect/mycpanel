<?php

namespace Tests\Feature;

use App\Jobs\Heartbeat;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Tests\TestCase;

/** The setup page: what is left to do after installing. */
class SetupChecksTest extends TestCase
{
    use RefreshDatabase;

    private function fakeAgent(array $over = []): void
    {
        $routes = $over + [
            'agent/v1/health' => Http::response(['status' => 'ok', 'version' => '0.22.0']),
            'agent/v1/panel/certificate' => Http::response(['host' => 'panel.example.com', 'self_signed' => false]),
            'agent/v1/panel' => Http::response(['host' => 'panel.example.com', 'port' => 8443, 'url' => 'https://panel.example.com:8443/', 'self_signed' => true, 'cert_error' => 'DNS problem: NXDOMAIN']),
            'agent/v1/firewall' => Http::response(['settings' => ['enabled' => true], 'managed' => []]),
            'agent/v1/limits*' => Http::response(['accounts' => [], 'quota' => false, 'quota_note' => '/home has no usrquota']),
            'agent/v1/mail' => Http::response(['error' => 'mail is not enabled'], 503),
            'agent/v1/backups/destinations' => Http::response(['local' => '/var/lib/mycpanel/backups']),
            'agent/v1/update' => Http::response(['current' => '0.22.0', 'available' => true, 'latest' => ['version' => '0.23.0'], 'settings' => ['auto' => false, 'channel' => 'stable'], 'log' => 'x']),
        ];
        Http::fake($routes);
    }

    public function test_the_page_lists_what_is_left_to_do(): void
    {
        config(['mycpanel.version' => '0.22.0', 'mail.default' => 'log', 'broadcasting.default' => 'log', 'mycpanel.security.require_admin_2fa' => true]);
        Cache::put('heartbeat.scheduler', now()->subSeconds(30)->timestamp);
        Cache::put('heartbeat.queue.default', now()->subSeconds(40)->timestamp);
        Cache::put('heartbeat.queue.long', now()->subSeconds(40)->timestamp);
        $this->fakeAgent();
        $admin = User::factory()->admin()->create();

        $this->actingAs($admin)->get(route('admin.setup'))->assertOk()
            ->assertSee('data-test="check-agent" data-status="ok"', false)
            ->assertSee('data-test="check-panel" data-status="warn"', false)->assertSee('NXDOMAIN')->assertSee('Get certificate now')
            ->assertSee('data-test="check-scheduler" data-status="ok"', false)
            ->assertSee('data-test="check-queue-default" data-status="ok"', false)
            ->assertSee('data-test="check-queue-backups" data-status="fail"', false)
            ->assertSee('data-test="check-alert-mail" data-status="warn"', false)
            ->assertSee('data-test="check-firewall" data-status="ok"', false)
            ->assertSee('data-test="check-quotas" data-status="warn"', false)->assertSee('usrquota')
            ->assertSee('data-test="check-mail" data-status="off"', false)
            ->assertSee('data-test="check-backups" data-status="warn"', false)
            ->assertSee('data-test="check-updates" data-status="warn"', false)->assertSee('Version 0.23.0 is available')
            ->assertSee('1 problem needs fixing.');

        Livewire::actingAs($admin)->test('pages::admin.setup')->call('getCertificate');
        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && str_ends_with($r->url(), '/v1/panel/certificate'));

        $this->actingAs(User::factory()->create())->get(route('admin.setup'))->assertForbidden();
    }

    public function test_an_unreachable_agent_is_the_only_check(): void
    {
        Http::fake(['agent/*' => Http::response(['error' => 'down'], 502)]);
        $this->actingAs(User::factory()->admin()->create())->get(route('admin.setup'))->assertOk()
            ->assertSee('data-test="check-agent" data-status="fail"', false)->assertSee('systemctl status mycpanel-agent');
    }

    public function test_a_version_mismatch_is_flagged(): void
    {
        config(['mycpanel.version' => '0.23.0']);
        $this->fakeAgent();
        $this->actingAs(User::factory()->admin()->create())->get(route('admin.setup'))
            ->assertSee('data-test="check-agent" data-status="warn"', false)->assertSee('The agent is version 0.22.0, the panel 0.23.0.');
    }

    public function test_heartbeats_mark_the_workers_alive(): void
    {
        (new Heartbeat('backups'))->handle();
        $this->assertEqualsWithDelta(now()->timestamp, Cache::get('heartbeat.queue.backups'), 2);
        $this->artisan('schedule:test', ['--name' => 'heartbeat'])->assertSuccessful();
        $this->assertNotNull(Cache::get('heartbeat.scheduler'));
    }

    public function test_a_worker_on_a_long_job_is_not_reported_as_down(): void
    {
        Cache::put('heartbeat.scheduler', now()->timestamp);
        foreach (['default', 'long', 'backups'] as $q) {
            Cache::put('heartbeat.queue.'.$q, now()->subHour()->timestamp);
        }
        $job = fn (string $queue, int $reserved) => DB::table('jobs')->insert(['queue' => $queue, 'payload' => '{}', 'attempts' => 1, 'reserved_at' => $reserved, 'available_at' => $reserved, 'created_at' => $reserved]);
        $job('backups', now()->subMinutes(50)->timestamp);
        $job('long', now()->subHours(5)->timestamp); // beyond any job's limit: its worker died
        $this->fakeAgent();

        $this->actingAs(User::factory()->admin()->create())->get(route('admin.setup'))->assertOk()
            ->assertSee('data-test="check-queue-backups" data-status="ok"', false)->assertSee('Busy with a long job.')
            ->assertSee('data-test="check-queue-long" data-status="fail"', false)
            ->assertSee('data-test="check-queue-default" data-status="fail"', false);
    }
}
