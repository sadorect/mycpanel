<?php

namespace Tests\Feature\Admin;

use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Tests\TestCase;

class LogViewerTest extends TestCase
{
    use RefreshDatabase;

    private function fakeAgent(array $lines = ['2026-01-01 nginx[1]: started']): void
    {
        Http::fake([
            'agent/v1/services' => Http::response([['name' => 'nginx', 'active' => 'active'], ['name' => 'redis', 'active' => 'active']]),
            'agent/v1/services/*/logs*' => Http::response(['name' => 'x', 'lines' => $lines]),
        ]);
    }

    public function test_only_admins_can_open_logs_or_download(): void
    {
        $this->get(route('admin.logs'))->assertRedirect(route('login'));
        $user = User::factory()->create();
        $this->actingAs($user)->get(route('admin.logs'))->assertForbidden();
        $this->actingAs($user)->get(route('admin.logs.download', 'nginx'))->assertForbidden();
    }

    public function test_shows_the_first_units_logs(): void
    {
        $this->fakeAgent();

        $this->actingAs(User::factory()->admin()->create())->get(route('admin.logs'))
            ->assertOk()->assertSee('nginx[1]: started')->assertSee('Download');
    }

    public function test_hostile_log_content_is_escaped(): void
    {
        $this->fakeAgent(['<script>alert(1)</script>', '<img src=x onerror=alert(2)>']);

        $html = $this->actingAs(User::factory()->admin()->create())->get(route('admin.logs'))->assertOk()->getContent();

        $this->assertStringNotContainsString('<script>alert(1)</script>', $html);
        $this->assertStringNotContainsString('<img src=x', $html);
        $this->assertStringContainsString('&lt;script&gt;alert(1)&lt;/script&gt;', $html);
    }

    public function test_filters_are_forwarded_to_the_agent(): void
    {
        $this->fakeAgent();

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.logs')
            ->set('unit', 'redis')->set('lines', 50)->set('priority', '3')->set('grep', 'oom')->call('load');

        Http::assertSent(fn (Request $r) => str_contains($r->url(), '/services/redis/logs')
            && str_contains($r->url(), 'lines=50') && str_contains($r->url(), 'priority=3') && str_contains($r->url(), 'grep=oom'));
    }

    public function test_invalid_input_is_rejected_before_calling_the_agent(): void
    {
        $this->fakeAgent();

        foreach ([['unit', 'sshd'], ['lines', 0], ['lines', 501], ['priority', '9'], ['grep', str_repeat('a', 101)]] as [$prop, $val]) {
            Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.logs')
                ->set($prop, $val)->call('load')->assertHasErrors($prop);
        }

        Http::assertSentCount(5 /* five mount-time service lists */ + 5 /* five mount-time log loads */);
    }

    public function test_agent_failure_is_reported_without_leaking_details(): void
    {
        Http::fake([
            'agent/v1/services' => Http::response([['name' => 'nginx', 'active' => 'active']]),
            'agent/v1/services/*/logs*' => Http::response(['error' => 'internal error'], 500),
        ]);

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.logs')->assertSee('Could not read logs');
    }

    public function test_a_timeout_gets_its_own_message(): void
    {
        Http::fake([
            'agent/v1/services' => Http::response([['name' => 'nginx', 'active' => 'active']]),
            'agent/v1/services/*/logs*' => Http::response(['error' => 'timed out'], 504),
        ]);

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.logs')->assertSee('timed out');
    }

    public function test_download_returns_plain_text_with_a_safe_filename(): void
    {
        $this->fakeAgent(['line one', 'line two']);

        $r = $this->actingAs(User::factory()->admin()->create())->get(route('admin.logs.download', ['unit' => 'nginx', 'priority' => '3']));

        $r->assertOk()->assertHeader('X-Content-Type-Options', 'nosniff');
        $this->assertStringStartsWith('text/plain', $r->headers->get('Content-Type'));
        $this->assertMatchesRegularExpression('/attachment; filename=nginx-\d{8}-\d{6}\.log/', $r->headers->get('Content-Disposition'));
        $this->assertSame("line one\nline two\n", $r->streamedContent());
    }

    public function test_download_rejects_bad_unit_names_and_priorities(): void
    {
        $this->fakeAgent();
        $admin = User::factory()->admin()->create();

        $this->actingAs($admin)->get('/admin/logs/'.rawurlencode('x"; evil').'/download')->assertNotFound();
        $this->actingAs($admin)->get(route('admin.logs.download', ['unit' => 'nginx', 'priority' => '99']))->assertStatus(422);
        Http::assertNothingSent();
    }

    public function test_download_of_a_unit_the_agent_refuses_is_a_404(): void
    {
        Http::fake(['agent/*' => Http::response(['error' => 'service not in allowlist'], 403)]);

        $this->actingAs(User::factory()->admin()->create())->get(route('admin.logs.download', 'sshd'))->assertNotFound();
    }
}
