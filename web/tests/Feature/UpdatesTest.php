<?php

namespace Tests\Feature;

use App\Models\AuditLog;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Tests\TestCase;

/** Admin → Updates: signed releases installed by the agent. */
class UpdatesTest extends TestCase
{
    use RefreshDatabase;

    private function agentStatus(array $over = []): array
    {
        return array_replace([
            'current' => '0.22.0', 'available' => true, 'log' => '/var/log/mycpanel/install.log',
            'latest' => ['version' => '0.23.0', 'prerelease' => false, 'published' => '2026-12-10T00:00:00Z', 'notes' => '- self-update', 'url' => 'https://example.test/rel'],
            'settings' => ['auto' => false, 'channel' => 'stable'], 'checked_at' => now()->subHour()->toIso8601String(),
        ], $over);
    }

    public function test_an_available_update_is_installed(): void
    {
        $admin = User::factory()->admin()->create();
        $running = false;
        Http::fake(function (Request $r) use (&$running) {
            return match (true) {
                str_ends_with($r->url(), '/v1/update/apply') => tap(Http::response(['state' => 'started', 'from' => '0.22.0', 'to' => '0.23.0']), function () use (&$running) {
                    $running = true;
                }),
                str_ends_with($r->url(), '/v1/update') => Http::response($this->agentStatus($running ? ['last' => ['state' => 'running', 'from' => '0.22.0', 'to' => '0.23.0', 'started' => now()->toIso8601String(), 'message' => 'installing 0.23.0']] : [])),
                default => Http::response(['error' => 'unexpected'], 500),
            };
        });

        $this->actingAs($admin)->get(route('admin.updates'))->assertOk()
            ->assertSee('0.23.0 is available')->assertSee('- self-update')->assertSee('Update now');

        Livewire::actingAs($admin)->test('pages::admin.updates')
            ->call('installUpdate')
            ->assertSee('Updating')->assertSee('installing 0.23.0')->assertDontSee('Update now');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/update/apply') && $r['version'] === '0.23.0');
        $this->assertSame(['from' => '0.22.0', 'to' => '0.23.0'], AuditLog::where('event', 'update.apply')->first()->metadata);
    }

    public function test_settings_and_check(): void
    {
        $admin = User::factory()->admin()->create();
        Http::fake([
            'agent/v1/update/settings' => Http::response(['auto' => true, 'channel' => 'beta']),
            'agent/v1/update/check' => Http::response($this->agentStatus(['available' => false, 'latest' => null, 'settings' => ['auto' => true, 'channel' => 'beta']])),
            'agent/v1/update' => Http::response($this->agentStatus(['last' => ['state' => 'rolled-back', 'from' => '0.21.0', 'to' => '0.22.0', 'started' => '2026-12-01T00:00:00Z', 'message' => 'the panel did not answer; 0.21.0 is running again']])),
        ]);
        Livewire::actingAs($admin)->test('pages::admin.updates')
            ->assertSee('rolled back')->assertSee('the panel did not answer')->assertSee('/var/log/mycpanel/install.log')
            ->set('auto', true)->set('channel', 'beta')->call('saveSettings')
            ->assertHasNoErrors()->assertSee('Up to date');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/update/settings') && $r['auto'] === true && $r['channel'] === 'beta');
        // an empty body goes as an object: the agent refuses []
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/update/check') && $r->body() === '{}');

        Livewire::actingAs($admin)->test('pages::admin.updates')->set('channel', 'nightly')->call('saveSettings')->assertHasErrors('channel');
    }

    public function test_agents_without_updates_and_non_admins(): void
    {
        Http::fake(['agent/v1/update' => Http::response(['error' => 'updates are not enabled'], 503)]);
        $this->actingAs(User::factory()->admin()->create())->get(route('admin.updates'))->assertOk()->assertSee('Update by running install.sh again');
        $this->actingAs(User::factory()->create())->get(route('admin.updates'))->assertForbidden();
    }
}
