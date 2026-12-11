<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Jobs\UpdateDomain;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Models\User;
use App\Services\Agent\AgentClient;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Queue;
use Livewire\Livewire;
use Tests\TestCase;

/** Per-site PHP limits, extra database logins and remote access, cron jobs. */
class Step8Test extends TestCase
{
    use RefreshDatabase;

    private function site(?User $owner = null, string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => ($owner ?? User::factory()->create())->id, 'system_user' => $user]);
        $d->forceFill(['status' => DomainStatus::Active, 'php_version' => '8.3'])->save();

        return $d;
    }

    private function phpInfo(): array
    {
        return ['versions' => ['8.3'], 'extensions' => ['8.3' => ['core', 'curl', 'intl', 'pdo_mysql']],
            'defaults' => ['memory_mb' => 256, 'upload_mb' => 64, 'max_execution_sec' => 60], 'default_max_children' => 5];
    }

    public function test_php_limits_are_previewed_and_queued(): void
    {
        Queue::fake();
        Http::fake(['agent/v1/php' => Http::response($this->phpInfo()),
            'agent/v1/domains/update' => Http::response(['status' => 'planned', 'steps' => ['rewrite PHP 8.3 FPM pool (memory 512 MB, uploads 200 MB, 60 s, 5 workers)']])]);
        $admin = User::factory()->admin()->create();
        $d = $this->site();

        Livewire::actingAs($admin)->test('pages::admin.domains')->call('editSettings', $d->id)
            ->assertSee('pdo_mysql')->assertSee('0 = default (256)')
            ->set('memoryMb', 8)->call('previewUpdate')->assertHasErrors('memoryMb')
            ->set('memoryMb', 512)->set('uploadMb', 200)->call('previewUpdate')->assertHasNoErrors()
            ->assertSee('memory 512 MB')->call('applyUpdate');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/domains/update') && $r['php_settings'] === ['memory_mb' => 512, 'upload_mb' => 200, 'max_execution_sec' => 0, 'max_children' => 0]);
        Queue::assertPushed(UpdateDomain::class, fn ($j) => $j->phpSettings['memory_mb'] === 512);
    }

    public function test_update_job_stores_the_settings(): void
    {
        Http::fake(['agent/v1/domains/update' => Http::response(['status' => 'updated'])]);
        $d = $this->site();
        $d->forceFill(['status' => DomainStatus::Updating])->save();
        UpdateDomain::dispatchSync($d->id, '8.3', '', null, ['memory_mb' => 512, 'upload_mb' => 0, 'max_execution_sec' => 0, 'max_children' => 0]);
        $this->assertSame(['memory_mb' => 512], $d->fresh()->php_settings);

        $d->refresh()->forceFill(['status' => DomainStatus::Updating])->save();
        (new UpdateDomain($d->id, '8.3', '', null, ['memory_mb' => 0, 'upload_mb' => 0, 'max_execution_sec' => 0, 'max_children' => 0]))->handle(app(AgentClient::class));
        $this->assertNull($d->fresh()->php_settings, 'all defaults');
    }

    private function db(User $owner): HostedDatabase
    {
        return HostedDatabase::create(['engine' => 'mysql', 'name' => 'shop_wp', 'owner_id' => $owner->id, 'system_user' => 'shop']);
    }

    private function dbList(array $logins = [], array $hosts = []): array
    {
        return [['engine' => 'mysql', 'name' => 'shop_wp', 'owner' => 'shop', 'remote_hosts' => $hosts, 'logins' => $logins]];
    }

    public function test_owner_adds_a_read_only_login_after_confirming_their_password(): void
    {
        $owner = User::factory()->create();
        $db = $this->db($owner);
        Http::fake(['agent/v1/databases' => Http::response($this->dbList()),
            'agent/v1/databases/logins' => Http::sequence()
                ->push(['status' => 'planned', 'steps' => ['create login shop_report with read-only (SELECT) on shop_wp']])
                ->push(['status' => 'planned', 'steps' => ['create login shop_report with read-only (SELECT) on shop_wp']])
                ->push(['status' => 'created', 'password' => 'Ro7pQ2mN9vR4tL8kW3sD6fH1'])]);

        $page = Livewire::actingAs($owner)->test('pages::database-access', ['database' => $db])
            ->set('suffix', 'Bad Name')->call('previewLogin')->assertHasErrors('suffix')
            ->set('suffix', 'report')->call('previewLogin')->assertSee('read-only (SELECT)')
            ->call('createLogin')->assertRedirect(route('password.confirm'));

        session()->put('auth.password_confirmed_at', time());
        Livewire::actingAs($owner)->test('pages::database-access', ['database' => $db])
            ->set('suffix', 'report')->call('previewLogin')->call('createLogin')->assertSee('Ro7pQ2mN9vR4tL8kW3sD6fH1');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/databases/logins') && $r['login'] === 'shop_report' && $r['read_only'] === true && $r['dry_run'] === false);
        $entry = AuditLog::where('event', 'database.login_created')->sole();
        $this->assertStringNotContainsString('Ro7p', json_encode($entry->metadata));
    }

    public function test_remote_hosts_on_mysql_show_the_new_password(): void
    {
        $owner = User::factory()->create();
        $db = $this->db($owner);
        session()->put('auth.password_confirmed_at', time());
        Http::fake(['agent/v1/databases' => Http::response($this->dbList([['name' => 'shop_ro', 'read_only' => true, 'remote_hosts' => []]])),
            'agent/v1/databases/hosts' => Http::sequence()
                ->push(['status' => 'planned', 'steps' => ['allow shop_ro from 203.0.113.7; sets a new password'], 'notes' => ['the mysql server accepts local connections only']])
                ->push(['status' => 'updated', 'password' => 'Rm7pQ2mN9vR4tL8kW3sD6fH1'])]);

        Livewire::actingAs($owner)->test('pages::database-access', ['database' => $db])
            ->assertSee('shop_ro')->assertSee('read-only')
            ->set('hostsText.shop_ro', "203.0.113.7\n")->call('previewHosts', 'shop_ro')
            ->assertSee('accepts local connections only')->call('applyHosts')->assertSee('Rm7pQ2mN9vR4tL8kW3sD6fH1');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/databases/hosts') && $r['hosts'] === ['203.0.113.7'] && $r['login'] === 'shop_ro');
    }

    public function test_access_page_is_limited_to_the_owner_and_admins(): void
    {
        Http::fake(['agent/v1/databases' => Http::response($this->dbList())]);
        $db = $this->db(User::factory()->create());
        $this->actingAs(User::factory()->create())->get(route('databases.access', $db))->assertForbidden();
        $this->actingAs(User::factory()->admin()->create())->get(route('databases.access', $db))->assertOk()->assertSee('shop_wp');
    }

    public function test_owner_manages_cron_jobs_for_own_accounts_only(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $this->site(null, 'other');
        $jobs = [['id' => 'ab12cd34', 'schedule' => '*/5 * * * *', 'command' => 'php artisan schedule:run', 'timeout_min' => 60, 'allow_overlap' => false, 'enabled' => true]];
        Http::fake(['agent/v1/cron?user=shop' => Http::response(['jobs' => $jobs]), 'agent/v1/cron' => Http::response(['status' => 'updated'])]);

        $page = Livewire::actingAs($owner)->test('pages::cron')->assertSet('account', 'shop')->assertSee('php artisan schedule:run');
        $page->call('toggle', 'ab12cd34');
        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && str_ends_with($r->url(), '/v1/cron') && $r['jobs'][0]['enabled'] === false);
        $page->call('edit', '')->set('schedule', '@daily')->set('command', 'php backup.php')->call('saveJob')->assertHasNoErrors();
        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && count($r['jobs'] ?? []) === 2 && $r['jobs'][1]['id'] === '' && $r['jobs'][1]['schedule'] === '@daily');
        $page->call('delete', 'ab12cd34');
        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && $r['jobs'] === []);
        $this->assertSame(3, AuditLog::where('event', 'like', 'cron.%')->count());

        $this->actingAs($owner)->get(route('cron', ['account' => 'other']))->assertOk();
        Http::assertNotSent(fn (Request $r) => str_contains($r->url(), 'user=other'));
        Livewire::actingAs($owner)->test('pages::cron')->set('account', 'other')->assertForbidden();
    }

    public function test_agent_rejection_of_a_schedule_is_shown(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        Http::fake(['agent/v1/cron?user=shop' => Http::response(['jobs' => []]),
            'agent/v1/cron' => Http::response(['error' => 'job 1: schedule minute field "61": "61" is not between 0 and 59'], 400)]);
        Livewire::actingAs($owner)->test('pages::cron')->call('edit', '')->set('schedule', '61 * * * *')->set('command', 'x')
            ->call('saveJob')->assertSee('is not between 0 and 59');
    }
}
