<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Hosting\PlanLimits;
use App\Jobs\ApplyPlanLimits;
use App\Jobs\CreateDomain;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Models\Plan;
use App\Models\User;
use App\Services\Agent\AgentClient;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Queue;
use Livewire\Livewire;
use Tests\TestCase;

/** Hosting plans: what customers may create, and their accounts' limits. */
class PlansTest extends TestCase
{
    use RefreshDatabase;

    private function site(User $owner, string $user = 'shop', ?string $domain = null): Domain
    {
        $d = Domain::create(['domain' => $domain ?? $user.'.com', 'owner_id' => $owner->id, 'system_user' => $user]);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function customer(array $plan): User
    {
        $p = Plan::create(['name' => 'Small'] + $plan);
        $u = User::factory()->create();
        $u->forceFill(['plan_id' => $p->id])->save();

        return $u->fresh();
    }

    public function test_admin_manages_plans_and_new_limits_reach_customers(): void
    {
        Queue::fake();
        $admin = User::factory()->admin()->create();
        $this->actingAs(User::factory()->create())->get(route('admin.plans'))->assertForbidden();
        $this->actingAs($admin)->get(route('admin.plans'))->assertOk()->assertSee('No plans yet.');

        Livewire::actingAs($admin)->test('pages::admin.plans')->call('edit')
            ->set('name', 'Small')->set('max.sites', '2')->set('max.mailboxes', '5')->set('maxMailboxMb', '1024')
            ->call('save')->assertHasNoErrors();
        $plan = Plan::firstWhere('name', 'Small');
        $this->assertSame(2, $plan->max_sites);
        $this->assertNull($plan->max_databases); // empty: no limit
        $this->assertNull($plan->limits);

        $customer = User::factory()->create();
        Livewire::actingAs($admin)->test('pages::admin.users')->call('setPlan', $customer->id, (string) $plan->id);
        $this->assertSame($plan->id, $customer->fresh()->plan_id);
        Queue::assertNotPushed(ApplyPlanLimits::class); // the plan sets no limits
        $this->assertTrue(AuditLog::where('event', 'plan.assigned')->exists());

        // limits added later go to every customer on the plan
        Livewire::actingAs($admin)->test('pages::admin.plans')->call('edit', $plan->id)
            ->assertSet('max.sites', '2')->set('setLimits', true)->set('limits.memory_mb', 512)->set('limits.disk_mb', 2048)
            ->call('save')->assertHasNoErrors();
        $this->assertSame(['cpu_percent' => 0, 'memory_mb' => 512, 'tasks' => 0, 'disk_mb' => 2048], $plan->fresh()->limits);
        Queue::assertPushed(ApplyPlanLimits::class, fn ($j) => $j->userId === $customer->id);

        // a plan in use cannot be deleted
        Livewire::actingAs($admin)->test('pages::admin.plans')->call('delete', $plan->id);
        $this->assertNotNull($plan->fresh());
        Livewire::actingAs($admin)->test('pages::admin.users')->call('setPlan', $customer->id, '');
        Livewire::actingAs($admin)->test('pages::admin.plans')->call('delete', $plan->id);
        $this->assertNull($plan->fresh());

        // customers cannot change plans
        Livewire::actingAs($customer)->test('pages::admin.users')->assertForbidden();
    }

    public function test_the_limits_job_sets_every_account_of_the_customer(): void
    {
        Http::fake(['agent/v1/limits' => Http::response(['status' => 'updated'])]);
        $customer = $this->customer(['limits' => ['cpu_percent' => 100, 'memory_mb' => 512, 'tasks' => 0, 'disk_mb' => 2048]]);
        $this->site($customer, 'shop');
        $this->site($customer, 'shop', 'shop2.com'); // same account
        $this->site($customer, 'blog');
        $this->site(User::factory()->create(), 'other');

        (new ApplyPlanLimits($customer->id))->handle(app(AgentClient::class));

        Http::assertSentCount(2);
        Http::assertSent(fn (Request $r) => $r['user'] === 'shop' && $r['custom'] === true && $r['limits']['memory_mb'] === 512);
        Http::assertSent(fn (Request $r) => $r['user'] === 'blog');
    }

    public function test_a_new_site_of_a_customer_with_plan_limits_gets_them(): void
    {
        Queue::fake([ApplyPlanLimits::class]);
        Http::fake(['agent/v1/domains' => Http::response(['status' => 'created'])]);
        $customer = $this->customer(['limits' => ['cpu_percent' => 0, 'memory_mb' => 256, 'tasks' => 0, 'disk_mb' => 0]]);
        $d = Domain::create(['domain' => 'new.com', 'owner_id' => $customer->id, 'system_user' => 'newsite']);

        (new CreateDomain($d->id))->handle(app(AgentClient::class));

        Queue::assertPushed(ApplyPlanLimits::class, fn ($j) => $j->userId === $customer->id);
    }

    public function test_sites_and_databases_beyond_the_plan_are_refused(): void
    {
        Queue::fake();
        Http::fake(['agent/*' => Http::response(['status' => 'created', 'steps' => []])]);
        $admin = User::factory()->admin()->create();
        $customer = $this->customer(['max_sites' => 1, 'max_databases' => 1]);
        $this->site($customer);
        HostedDatabase::create(['engine' => 'mysql', 'name' => 'shop_wp', 'owner_id' => $customer->id, 'system_user' => 'shop']);

        Livewire::actingAs($admin)->test('pages::admin.domains')
            ->set('domain', 'second.com')->set('ownerId', (string) $customer->id)->set('systemUser', 'second')
            ->call('previewCreate')->assertSet('preview', null)->assertSee('allows 1 sites (1 in use)');
        $this->assertFalse(Domain::where('domain', 'second.com')->exists());

        // a failed site does not count
        Domain::where('domain', 'shop.com')->update(['status' => DomainStatus::Failed]);
        Livewire::actingAs($admin)->test('pages::admin.domains')
            ->set('domain', 'second.com')->set('ownerId', (string) $customer->id)->set('systemUser', 'second')
            ->call('previewCreate')->assertSet('previewError', null);
    }

    public function test_mailboxes_cron_jobs_and_apps_beyond_the_plan_are_refused(): void
    {
        $customer = $this->customer(['max_mailboxes' => 2, 'max_mailbox_mb' => 500, 'max_cron_jobs' => 1, 'max_apps' => 1]);
        $this->site($customer);
        Http::fake([
            'agent/v1/mail/domain?*' => Http::response(['domain' => 'shop.com', 'user' => 'shop', 'hostname' => 'mail.host.net', 'size_limit_mb' => 25, 'zone_hosted' => false, 'mailboxes' => [], 'aliases' => [], 'records' => []]),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true], 'domains' => [['domain' => 'shop.com', 'user' => 'shop', 'mailboxes' => 2, 'aliases' => 0], ['domain' => 'x.com', 'mailboxes' => 9]]]),
            'agent/v1/mail/mailboxes' => Http::response(['status' => 'created', 'password' => 'x']),
            'agent/v1/cron?*' => Http::response(['jobs' => [['id' => 'a1', 'schedule' => '@daily', 'command' => 'x', 'timeout_min' => 60, 'allow_overlap' => false, 'enabled' => true]]]),
            'agent/v1/cron' => Http::response(['status' => 'updated']),
            'agent/v1/apps?*' => Http::response(['apps' => [['domain' => 'shop.com', 'name' => 'api', 'user' => 'shop', 'kind' => 'custom', 'command' => './api', 'dir' => '', 'port' => 20001, 'path' => '/api', 'env' => [], 'enabled' => true, 'unit' => 'u',
                'status' => ['state' => 'active', 'sub_state' => 'running', 'pid' => 1, 'restarts' => 0, 'since' => 0, 'memory_bytes' => 0]]]]),
            'agent/v1/apps' => Http::response(['status' => 'created', 'app' => []]),
        ]);

        // too large, then too many
        Livewire::actingAs($customer)->test('pages::mail')->set('newLocal', 'sales')->set('newQuota', 0)->call('createMailbox')->assertHasErrors('newQuota');
        Livewire::actingAs($customer)->test('pages::mail')->set('newLocal', 'sales')->set('newQuota', 2000)->call('createMailbox')->assertHasErrors('newQuota');
        Livewire::actingAs($customer)->test('pages::mail')->set('newLocal', 'sales')->set('newQuota', 100)->call('createMailbox')
            ->assertSet('error', fn ($e) => str_contains((string) $e, 'allows 2 mailboxes (2 in use)'));
        Http::assertNotSent(fn (Request $r) => str_ends_with($r->url(), '/v1/mail/mailboxes'));

        Livewire::actingAs($customer)->test('pages::cron')->call('edit', '')->set('schedule', '@hourly')->set('command', 'php y.php')->call('saveJob')
            ->assertSet('error', fn ($e) => str_contains((string) $e, 'allows 1 cron jobs'));
        // editing an existing job is fine
        Livewire::actingAs($customer)->test('pages::cron')->call('edit', 'a1')->set('command', 'php z.php')->call('saveJob')->assertSet('error', null);
        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && str_ends_with($r->url(), '/v1/cron') && count($r['jobs']) === 1);

        Livewire::actingAs($customer)->test('pages::apps')->call('edit', '')->set('name', 'worker')->set('kind', 'custom')->set('command', './w')->call('save')
            ->assertSet('error', fn ($e) => str_contains((string) $e, 'allows 1 apps'));
        Http::assertNotSent(fn (Request $r) => $r->method() === 'POST' && str_ends_with($r->url(), '/v1/apps'));
    }

    public function test_customers_without_a_plan_have_no_limits_and_the_dashboard_shows_usage(): void
    {
        Http::fake(['agent/v1/mail' => Http::response(['domains' => [['domain' => 'shop.com', 'mailboxes' => 3], ['domain' => 'cust.com', 'mailboxes' => 3]]])]);
        $free = User::factory()->create();
        $this->site($free);
        $this->assertNull(app(PlanLimits::class)->refusal($free, 'sites', 100));
        $this->actingAs($free)->get(route('dashboard'))->assertOk()->assertDontSee('Your plan');

        $customer = $this->customer(['max_sites' => 3, 'max_mailboxes' => 3, 'description' => 'For small shops']);
        $this->site($customer, 'cust', 'cust.com');
        $this->actingAs($customer)->get(route('dashboard'))->assertOk()
            ->assertSee('Your plan: Small')->assertSee('For small shops')->assertSee('1 / 3')->assertSee('3 / 3')->assertSee('Limit reached');
    }
}
