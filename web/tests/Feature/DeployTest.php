<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Jobs\RunDeployment;
use App\Models\Alert;
use App\Models\AuditLog;
use App\Models\Deployment;
use App\Models\Domain;
use App\Models\SiteDeploy;
use App\Models\User;
use App\Models\WordPressInstall;
use App\Services\Agent\AgentClient;
use App\Services\Alerts\Alerts;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Queue;
use Livewire\Livewire;
use Tests\TestCase;

/** Git deploys: settings, webhooks, the job that follows a run, rollback and turning off. */
class DeployTest extends TestCase
{
    use RefreshDatabase;

    private function site(User $owner, string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => $owner->id, 'system_user' => $user, 'web_dir' => 'public']);
        $d->forceFill(['status' => DomainStatus::Active, 'php_version' => '8.4'])->save();

        return $d;
    }

    private function configured(Domain $d, array $over = []): SiteDeploy
    {
        return SiteDeploy::create($over + ['domain_id' => $d->id, 'repo' => 'git@github.com:me/shop.git', 'branch' => 'main',
            'build_script' => 'composer install', 'shared' => ['.env', 'storage/'], 'auto_deploy' => true, 'health_path' => '/up']);
    }

    public function test_owner_sets_up_deploys_for_own_sites_only(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $this->site(User::factory()->create(), 'other');
        Http::fake([
            'agent/v1/deploy/key' => Http::response(['public_key' => 'ssh-ed25519 AAAAkey mycpanel deploy shop.com', 'fingerprint' => '256 SHA256:abc mycpanel (ED25519)']),
            'agent/v1/deploy/check' => Http::response(['commit' => str_repeat('a', 40), 'host_keys' => ['ED25519 SHA256:hostkey']]),
            'agent/v1/deploy/releases*' => Http::response(['releases' => []]),
        ]);

        $this->actingAs($owner)->get(route('deploy'))->assertOk()->assertSee('Set up Git deploys');
        $page = Livewire::actingAs($owner)->test('pages::deploy')->assertSet('site', 'shop.com')
            ->call('edit')->assertSet('preset', 'laravel')->assertSet('healthPath', '/up')
            ->assertSet('sharedText', ".env\nstorage/");
        $page->set('repo', 'git@github.com:me/shop.git; rm -rf /')->call('save')->assertHasErrors('repo');
        $page->set('repo', 'git@github.com:me/shop.git')->set('sharedText', '../etc')->call('save')->assertHasErrors('sharedText');
        $page->set('sharedText', ".env\nstorage/")->call('save')->assertHasNoErrors()->assertSet('editing', false)
            ->assertSee('ssh-ed25519 AAAAkey')->assertSee('/api/hooks/deploy/');

        $c = SiteDeploy::firstOrFail();
        $this->assertSame(['.env', 'storage/'], $c->shared);
        $this->assertSame(32, strlen($c->hook_id));
        $this->assertNotSame($c->getRawOriginal('webhook_secret'), $c->webhook_secret, 'the secret is stored encrypted');
        $this->assertDatabaseHas('audit_logs', ['event' => 'deploy.configured']);

        $page->call('checkAccess');
        $this->assertSame(['ED25519 SHA256:hostkey'], $c->fresh()->host_keys);
        $page->assertSee('ED25519 SHA256:hostkey');

        // the secret is hidden until asked for
        $page->assertDontSee($c->webhook_secret)->call('toggleSecret')->assertSee($c->webhook_secret);

        // another owner's site is out of reach
        Livewire::actingAs($owner)->test('pages::deploy', ['site' => 'other.com'])->assertSet('site', 'shop.com');
        Livewire::actingAs($owner)->test('pages::deploy')->set('site', 'other.com')->assertForbidden();
    }

    public function test_deploy_now_queues_one_run_and_shows_the_log(): void
    {
        Queue::fake();
        $owner = User::factory()->create();
        $this->configured($this->site($owner));
        Http::fake([
            'agent/v1/deploy/releases*' => Http::response(['releases' => []]),
            'agent/v1/deploy/status*' => Http::response(['run' => ['state' => 'running'], 'log' => "==> Fetching main\n", 'next_offset' => 18]),
        ]);
        $page = Livewire::actingAs($owner)->test('pages::deploy')->call('deployNow');
        Queue::assertPushed(RunDeployment::class, 1);
        $run = Deployment::firstOrFail();
        $this->assertSame(['manual', 'queued', $owner->id], [$run->trigger, $run->status, $run->requested_by]);
        $page->assertSet('logFor', $run->id)->assertSee('Waiting to start');

        // a second request while the first still waits joins it
        $page->call('deployNow');
        $this->assertSame(1, Deployment::count());

        $run->forceFill(['status' => 'running'])->save();
        $page->call('refreshLog')->assertSet('logOffset', 18)->assertSee('==&gt; Fetching main', false);
    }

    public function test_job_starts_follows_and_finishes_a_run(): void
    {
        $owner = User::factory()->create();
        $d = $this->site($owner);
        $this->configured($d);
        $run = Deployment::create(['domain_id' => $d->id, 'trigger' => 'webhook', 'branch' => 'main']);
        $commit = str_repeat('b', 40);
        Http::fake([
            'agent/v1/deploy/start' => Http::response(['id' => (string) $run->id, 'state' => 'running']),
            'agent/v1/deploy/status*' => Http::sequence()
                ->push(['run' => ['state' => 'running', 'commit' => $commit, 'message' => 'Fix the cart'], 'log' => '', 'next_offset' => 0])
                ->push(['run' => ['state' => 'succeeded', 'commit' => $commit, 'message' => 'Fix the cart', 'release' => '20261212-100000-bbbbbbb',
                    'previous' => 'before-deploy', 'finished_at' => '2026-12-12T10:01:00Z'], 'log' => '', 'next_offset' => 0]),
        ]);
        app(Alerts::class)->raise('deploy:shop.com', 'deploy', Alert::WARNING, 'old failure', 'x', $owner);

        $job = new RunDeployment($run->id);
        $job->handle(app(AgentClient::class), app(Alerts::class));
        $this->assertSame('running', $run->fresh()->status);
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/deploy/start') && $r['id'] === (string) $run->id
            && $r['repo'] === 'git@github.com:me/shop.git' && $r['shared'] === ['.env', 'storage/'] && $r['health_path'] === '/up' && $r['commit'] === '');

        $job->handle(app(AgentClient::class), app(Alerts::class));
        $this->assertSame(['running', $commit], [$run->fresh()->status, $run->fresh()->commit]);

        $job->handle(app(AgentClient::class), app(Alerts::class));
        $run->refresh();
        $this->assertSame(['succeeded', '20261212-100000-bbbbbbb', 'before-deploy'], [$run->status, $run->release, $run->previous]);
        $this->assertNull(Alert::open()->where('key', 'deploy:shop.com')->first(), 'a good deploy resolves the alert');
        $this->assertDatabaseHas('audit_logs', ['event' => 'deploy.succeeded']);
    }

    public function test_failed_run_raises_an_alert_and_waits_for_a_busy_site(): void
    {
        $owner = User::factory()->create();
        $d = $this->site($owner);
        $this->configured($d);
        $run = Deployment::create(['domain_id' => $d->id, 'trigger' => 'manual', 'branch' => 'main']);
        Http::fake([
            'agent/v1/deploy/start' => Http::sequence()
                ->push(['error' => 'deploy 3 of shop.com is still running'], 409)
                ->push(['id' => (string) $run->id]),
            'agent/v1/deploy/status*' => Http::sequence()
                ->push(['error' => 'no deploy run'], 404) // the 409 was another run
                ->push(['run' => ['state' => 'failed', 'rolled_back' => true, 'error' => 'the site failed its health check (500); before-deploy is live again'], 'log' => '', 'next_offset' => 0]),
        ]);
        $job = new RunDeployment($run->id);
        $job->handle(app(AgentClient::class), app(Alerts::class));
        $this->assertSame('queued', $run->fresh()->status, 'waits while another deploy runs');
        $job->handle(app(AgentClient::class), app(Alerts::class));
        $this->assertSame('running', $run->fresh()->status);
        $job->handle(app(AgentClient::class), app(Alerts::class));
        $run->refresh();
        $this->assertSame(['failed', true], [$run->status, $run->rolled_back]);
        $alert = Alert::open()->where('key', 'deploy:shop.com')->firstOrFail();
        $this->assertSame($owner->id, $alert->owner_id);
        $this->assertStringContainsString('health check', $alert->message);
    }

    public function test_webhooks_check_the_signature_and_branch(): void
    {
        Queue::fake();
        $d = $this->site(User::factory()->create());
        $c = $this->configured($d);
        $url = '/api/hooks/deploy/'.$c->hook_id;
        $body = json_encode(['ref' => 'refs/heads/main', 'after' => str_repeat('c', 40)]);
        $sign = fn (string $b, ?string $secret = null) => 'sha256='.hash_hmac('sha256', $b, $secret ?? $c->webhook_secret);
        $post = fn (string $b, array $headers) => $this->call('POST', $url, [], [], [], collect($headers)
            ->mapWithKeys(fn ($v, $k) => ['HTTP_'.strtoupper(str_replace('-', '_', $k)) => $v])->all() + ['CONTENT_TYPE' => 'application/json'], $b);

        $post($body, ['X-Hub-Signature-256' => $sign($body, 'wrong')])->assertForbidden();
        $post($body, [])->assertForbidden();
        $this->call('POST', '/api/hooks/deploy/'.str_repeat('x', 32), [], [], [], ['HTTP_X_HUB_SIGNATURE_256' => $sign($body), 'CONTENT_TYPE' => 'application/json'], $body)->assertForbidden();
        $post('{"zen":"hi"}', ['X-Hub-Signature-256' => $sign('{"zen":"hi"}'), 'X-GitHub-Event' => 'ping'])->assertOk()->assertJsonPath('message', 'pong');
        $other = json_encode(['ref' => 'refs/heads/dev']);
        $post($other, ['X-Hub-Signature-256' => $sign($other)])->assertStatus(202)->assertJsonPath('message', 'Not the deployed branch (main): ignored.');
        Queue::assertNothingPushed();

        $post($body, ['X-Hub-Signature-256' => $sign($body), 'X-GitHub-Event' => 'push'])->assertStatus(202)->assertJsonPath('message', 'Deploy queued.');
        Queue::assertPushed(RunDeployment::class, 1);
        $this->assertSame('webhook', Deployment::firstOrFail()->trigger);
        $this->assertStringContainsString(str_repeat('c', 40), json_encode(AuditLog::where('event', 'deploy.queued')->firstOrFail()->toArray()));

        // GitLab sends the secret as a token; Gitea signs without the prefix
        $post($body, ['X-Gitlab-Token' => $c->webhook_secret, 'X-Gitlab-Event' => 'Push Hook'])->assertStatus(202);
        $post($body, ['X-Gitea-Signature' => hash_hmac('sha256', $body, $c->webhook_secret)])->assertStatus(202);
        $this->assertSame(1, Deployment::count(), 'pushes while one waits join it');

        $c->update(['auto_deploy' => false]);
        Deployment::query()->update(['status' => 'succeeded']);
        $post($body, ['X-Hub-Signature-256' => $sign($body)])->assertStatus(202)->assertJsonPath('message', 'Automatic deploys are off for this site.');
        $this->assertSame(1, Deployment::count());
    }

    public function test_rollback_and_turning_off(): void
    {
        $owner = User::factory()->create();
        $d = $this->site($owner);
        $this->configured($d);
        Http::fake([
            'agent/v1/deploy/releases*' => Http::response(['releases' => [
                ['name' => '20261212-100000-bbbbbbb', 'commit' => str_repeat('b', 40), 'message' => 'New cart', 'created' => '2026-12-12T10:00:00Z', 'current' => true],
                ['name' => 'before-deploy', 'message' => 'Files from before the first deploy', 'created' => '2026-12-01T10:00:00Z', 'current' => false],
            ]]),
            'agent/v1/deploy/activate' => Http::response(['release' => 'before-deploy', 'previous' => '20261212-100000-bbbbbbb']),
            'agent/v1/deploy/disable' => Http::response(['release' => 'before-deploy', 'removed' => ['releases/20261212-100000-bbbbbbb', 'the deploy key and the repository cache']]),
        ]);
        $page = Livewire::actingAs($owner)->test('pages::deploy')->assertSee('New cart')->assertSee('before-deploy')
            ->call('confirmActivate', 'before-deploy')->call('activate');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/deploy/activate') && $r['release'] === 'before-deploy');
        $this->assertDatabaseHas('audit_logs', ['event' => 'deploy.release_activated']);

        $page->call('confirmDisable')->assertSee('releases/20261212-100000-bbbbbbb')
            ->set('confirmDomain', 'wrong.com')->call('disable')->assertHasErrors('confirmDomain');
        $this->assertNotNull($d->deploy()->first());
        $page->set('confirmDomain', 'shop.com')->call('disable')->assertHasNoErrors();
        $this->assertNull($d->deploy()->first());
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/deploy/disable') && $r['dry_run'] === false);
        $this->assertDatabaseHas('audit_logs', ['event' => 'deploy.disabled']);
    }

    public function test_api_and_wordpress_guard(): void
    {
        Queue::fake();
        $owner = User::factory()->create();
        $d = $this->site($owner);
        $read = $owner->createToken('r', ['read'])->plainTextToken;
        $write = $owner->createToken('w', ['read', 'write'])->plainTextToken;
        $this->withToken($write)->postJson('/api/v1/sites/shop.com/deploy')->assertStatus(422);
        $this->configured($d);
        $this->app['auth']->forgetGuards();
        $this->withToken($read)->postJson('/api/v1/sites/shop.com/deploy')->assertForbidden();
        $this->app['auth']->forgetGuards();
        $this->withToken($write)->postJson('/api/v1/sites/shop.com/deploy')->assertStatus(202)->assertJsonPath('trigger', 'api');
        $this->app['auth']->forgetGuards();
        $this->withToken($read)->getJson('/api/v1/sites/shop.com/deployments')->assertOk()->assertJsonCount(1, 'deployments');
        Queue::assertPushed(RunDeployment::class);

        Livewire::actingAs($owner)->test('pages::wordpress')->set('site', 'shop.com')->set('title', 'Shop')->set('admin', 'ann')
            ->set('email', 'ann@example.net')->call('install')->assertHasErrors('site');
        $this->assertSame(0, WordPressInstall::count());
    }
}
