<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Models\Alert;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Tests\TestCase;

/** App processes: queue workers, Reverb, Octane and Go/Rust/Node apps. */
class AppsTest extends TestCase
{
    use RefreshDatabase;

    private function site(User $owner, string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => $owner->id, 'system_user' => $user]);
        $d->forceFill(['status' => DomainStatus::Active, 'php_version' => '8.3'])->save();

        return $d;
    }

    private function app(array $over = []): array
    {
        return $over + ['domain' => 'shop.com', 'name' => 'api', 'user' => 'shop', 'kind' => 'custom', 'command' => './api', 'dir' => 'app',
            'port' => 20001, 'path' => '/api', 'env' => ['DATABASE_URL' => 'postgres://x'], 'enabled' => true, 'unit' => 'mycpanel-app-shop.com_api.service',
            'status' => ['state' => 'active', 'sub_state' => 'running', 'pid' => 42, 'restarts' => 0, 'since' => now()->subHour()->timestamp, 'memory_bytes' => 50 << 20]];
    }

    public function test_owner_adds_and_runs_apps_of_own_sites_only(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $this->site(User::factory()->create(), 'other');
        Http::fake([
            'agent/v1/apps?domain=shop.com' => Http::response(['apps' => [$this->app()]]),
            'agent/v1/apps/action' => Http::response(['status' => 'restarted']),
            'agent/v1/apps/logs*' => Http::response(['lines' => ['2026-12-11T10:00:00+0000 host app: listening on 127.0.0.1:20001']]),
            'agent/v1/apps/delete' => Http::response(['status' => 'deleted']),
            'agent/v1/apps' => Http::response(['status' => 'created', 'app' => $this->app(['name' => 'queue', 'kind' => 'laravel-queue', 'port' => 0])]),
        ]);

        $this->actingAs($owner)->get(route('apps'))->assertOk()->assertSee('Apps');
        $page = Livewire::actingAs($owner)->test('pages::apps')->assertSet('site', 'shop.com')
            ->assertSee('shop.com/api')->assertSee('127.0.0.1:20001')->assertSee('Running')->assertSee('50 MB');

        $page->call('edit', '')->set('name', 'queue')->set('kind', 'laravel-queue')->assertSet('path', '')
            ->set('command', '--queue=high,default')->set('envText', "# comment\nQUEUE_CONNECTION=redis\n\nSECRET=s3cr3t=yes")
            ->call('save')->assertHasNoErrors()->assertSet('editing', null);
        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && str_ends_with($r->url(), '/v1/apps')
            && $r['kind'] === 'laravel-queue' && $r['env'] === ['QUEUE_CONNECTION' => 'redis', 'SECRET' => 's3cr3t=yes'] && $r['domain'] === 'shop.com');
        $log = AuditLog::where('event', 'app.created')->firstOrFail();
        $this->assertStringNotContainsString('s3cr3t', json_encode($log->toArray()));

        $page->call('edit', '')->set('kind', 'laravel-reverb')->assertSet('path', '/app')->set('kind', 'laravel-octane')->assertSet('path', '/');
        $page->call('edit', '')->set('name', 'Bad Name')->set('command', 'x')->call('save')->assertHasErrors('name');
        $page->call('edit', '')->set('name', 'x')->set('command', 'x')->set('envText', 'not a line')->call('save')->assertHasErrors('envText');
        $page->call('edit', '')->set('name', 'x')->set('kind', 'custom')->set('command', '')->call('save')->assertHasErrors('command');

        $page->call('action', 'api', 'restart');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/apps/action') && $r['action'] === 'restart' && $r['name'] === 'api');
        $page->call('showLogs', 'api')->assertSee('listening on 127.0.0.1:20001');
        $page->call('confirmDelete', 'api')->call('delete');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/apps/delete') && $r['name'] === 'api');
        $this->assertSame(['app.created', 'app.deleted', 'app.restart'], AuditLog::where('event', 'like', 'app.%')->orderBy('event')->pluck('event')->all());

        Livewire::actingAs($owner)->test('pages::apps')->set('site', 'other.com')->assertForbidden();
        Livewire::actingAs($owner)->test('pages::apps')->call('action', 'api', 'rm -rf')->assertStatus(400);
    }

    public function test_a_failed_start_shows_the_apps_output(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        Http::fake([
            'agent/v1/apps?domain=shop.com' => Http::response(['apps' => []]),
            'agent/v1/apps' => Http::response(['error' => "api did not stay running (activating/auto-restart); its last output:\npanic: no DATABASE_URL"], 400),
        ]);
        Livewire::actingAs($owner)->test('pages::apps')->call('edit', '')->set('name', 'api')->set('command', './api')->call('save')
            ->assertSet('editing', '')->assertSee('panic: no DATABASE_URL');
        $this->assertSame(0, AuditLog::where('event', 'like', 'app.%')->count());
    }

    public function test_disabled_apps_feature_is_explained(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        Http::fake(['agent/v1/apps*' => Http::response(['error' => 'app processes are not enabled on this agent (--apps)'], 503)]);
        Livewire::actingAs($owner)->test('pages::apps')->assertSee('start it with --apps');
    }

    public function test_health_check_alerts_the_owner_about_crashing_apps(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $failing = $this->app(['status' => ['state' => 'failed', 'sub_state' => 'failed', 'restarts' => 10]]);
        $looping = $this->app(['name' => 'queue', 'status' => ['state' => 'activating', 'sub_state' => 'auto-restart', 'restarts' => 3]]);
        $stopped = $this->app(['name' => 'off', 'enabled' => false, 'status' => ['state' => 'failed', 'sub_state' => 'failed', 'restarts' => 0]]);
        Http::fake([
            'agent/v1/health' => Http::response(['status' => 'ok']),
            'agent/v1/system/info' => Http::response(['disks' => []]),
            'agent/v1/services*' => Http::response(['services' => []]),
            'agent/v1/limits*' => Http::response(['error' => 'off'], 503),
            'agent/v1/apps*' => Http::sequence()->push(['apps' => [$failing, $looping, $stopped]])->push(['apps' => [$this->app()]]),
        ]);
        $this->artisan('mycpanel:check-health')->assertSuccessful();
        $alerts = Alert::open()->orderBy('key')->get();
        $this->assertSame(['app:shop.com:api', 'app:shop.com:queue'], $alerts->pluck('key')->all());
        $this->assertSame([Alert::CRITICAL, Alert::WARNING], $alerts->pluck('severity')->all());
        $this->assertTrue($alerts->every(fn ($a) => $a->owner_id === $owner->id));

        $this->artisan('mycpanel:check-health')->assertSuccessful();
        $this->assertSame(0, Alert::open()->where('kind', 'app')->count());
    }
}
