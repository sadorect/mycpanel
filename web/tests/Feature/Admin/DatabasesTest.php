<?php

namespace Tests\Feature\Admin;

use App\Enums\DatabaseStatus;
use App\Enums\DomainStatus;
use App\Jobs\DeleteDatabase;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Queue;
use Livewire\Livewire;
use Tests\TestCase;

class DatabasesTest extends TestCase
{
    use RefreshDatabase;

    private const PW = 'Generated-Pass-AbC123xyz';

    private function fakeAgent(array $routes = []): void
    {
        Http::fake($routes + [
            'agent/v1/databases/engines' => Http::response([['engine' => 'mysql', 'version' => '8.4.13'], ['engine' => 'postgresql', 'error' => 'connection refused']]),
            'agent/v1/databases' => Http::response([]),
        ]);
    }

    private function site(string $user = 'shop'): User
    {
        $owner = User::factory()->create();
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => $owner->id, 'system_user' => $user]);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $owner;
    }

    private function page(User $u)
    {
        return Livewire::actingAs($u)->test('pages::admin.databases');
    }

    private function db(User $owner, string $name = 'shop_wp', string $engine = 'mysql'): HostedDatabase
    {
        return HostedDatabase::create(['engine' => $engine, 'name' => $name, 'owner_id' => $owner->id, 'system_user' => explode('_', $name)[0]]);
    }

    public function test_access_control(): void
    {
        $this->get(route('admin.databases'))->assertRedirect(route('login'));
        $user = User::factory()->create();
        $this->actingAs($user)->get(route('admin.databases'))->assertForbidden();
    }

    public function test_only_reachable_engines_and_site_accounts_are_offered(): void
    {
        $this->fakeAgent();
        $this->site('shop');
        $pending = Domain::create(['domain' => 'new.com', 'owner_id' => User::factory()->create()->id, 'system_user' => 'newbie']);

        $this->page(User::factory()->admin()->create())
            ->assertSet('engine', 'mysql')
            ->assertSee('PostgreSQL is configured but not reachable')
            ->assertSee('shop (')->assertDontSee('newbie (');
    }

    public function test_validation(): void
    {
        $this->fakeAgent();
        $owner = $this->site('shop');
        $this->db($owner, 'shop_taken');
        $admin = User::factory()->admin()->create();

        foreach ([['suffix', 'Bad-Name'], ['suffix', 'a__b'], ['suffix', str_repeat('a', 28)], ['suffix', 'taken'], ['account', 'nobody'], ['engine', 'postgresql']] as [$prop, $value]) {
            $this->page($admin)->set('account', 'shop')->set('suffix', 'wp')->set($prop, $value)
                ->call('previewCreate')->assertHasErrors($prop);
        }
        Http::assertNotSent(fn (Request $r) => $r->method() === 'POST');
    }

    public function test_create_shows_the_password_once_and_never_stores_it(): void
    {
        $this->fakeAgent(['agent/v1/databases' => function (Request $r) {
            return $r->method() === 'GET' ? Http::response([]) : Http::response($r['dry_run']
                ? ['status' => 'planned', 'steps' => ['create mysql login shop_wp (local connections only, at most 30 at once)']]
                : ['status' => 'created', 'steps' => [], 'password' => self::PW]);
        }]);
        $owner = $this->site('shop');
        $admin = User::factory()->admin()->create();

        $c = $this->page($admin)->set('account', 'shop')->set('suffix', 'WP')->call('create')->assertStatus(422);

        $c = $this->page($admin)->set('account', 'shop')->set('suffix', 'wp')
            ->call('previewCreate')->assertSee('at most 30 at once')
            ->call('create')->assertSet('revealed.password', self::PW)->assertSee(self::PW);

        $db = HostedDatabase::sole();
        $this->assertSame(['mysql', 'shop_wp', $owner->id, 'shop'], [$db->engine, $db->name, $db->owner_id, $db->system_user]);
        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && $r['owner'] === 'shop' && $r['name'] === 'shop_wp' && $r['dry_run'] === false);

        $c->call('forgetPassword')->assertSet('revealed', null)->assertDontSee(self::PW);
        $this->assertSame($admin->id, AuditLog::where('event', 'database.created')->sole()->actor_id);
        $this->assertPasswordNowhereInTheDatabase(self::PW);
    }

    public function test_create_refused_by_the_agent_creates_no_row(): void
    {
        $this->fakeAgent(['agent/v1/databases' => function (Request $r) {
            return $r->method() === 'GET' ? Http::response([]) : ($r['dry_run']
                ? Http::response(['status' => 'planned', 'steps' => []])
                : Http::response(['error' => 'a database login named shop_wp already exists and was not created by mycpanel'], 409));
        }]);
        $this->site('shop');
        $this->page(User::factory()->admin()->create())->set('account', 'shop')->set('suffix', 'wp')
            ->call('previewCreate')->call('create')->assertSee('not created by mycpanel')->assertSet('revealed', null);
        $this->assertSame(0, HostedDatabase::count());
    }

    public function test_password_reset_needs_a_recently_confirmed_password(): void
    {
        $this->fakeAgent(['agent/v1/databases/password' => Http::response(['status' => 'password_set', 'password' => self::PW])]);
        $db = $this->db($this->site('shop'));
        $admin = User::factory()->admin()->create();

        $this->page($admin)->call('resetPassword', $db->id)->assertRedirect(route('password.confirm'));
        Http::assertNotSent(fn (Request $r) => str_ends_with($r->url(), '/password'));
        $this->assertSame(route('admin.databases'), session('url.intended'));

        session(['auth.password_confirmed_at' => time()]);
        $this->page($admin)->call('resetPassword', $db->id)->assertSet('revealed.password', self::PW);
        $this->assertSame(1, AuditLog::where('event', 'database.password_reset')->count());
        $this->assertPasswordNowhereInTheDatabase(self::PW);
    }

    public function test_owners_reset_only_their_own_database_passwords(): void
    {
        $this->fakeAgent(['agent/v1/databases/password' => Http::response(['status' => 'password_set', 'password' => self::PW])]);
        $alice = $this->site('alice');
        $bob = $this->site('bobby');
        $mine = $this->db($alice, 'alice_wp');
        $theirs = $this->db($bob, 'bobby_wp');
        session(['auth.password_confirmed_at' => time()]);

        Livewire::actingAs($alice)->test('pages::sites')->call('resetPassword', $theirs->id)->assertNotFound();
        Livewire::actingAs($alice)->test('pages::sites')->call('resetPassword', $mine->id)->assertSet('revealed.password', self::PW);
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/password') && $r['name'] === 'alice_wp');
        Http::assertNotSent(fn (Request $r) => str_ends_with($r->url(), '/password') && $r['name'] === 'bobby_wp');
    }

    public function test_my_sites_lists_own_databases_with_connection_details_and_size(): void
    {
        Http::fake(['agent/v1/databases' => Http::response([['engine' => 'postgresql', 'name' => 'alice_app', 'owner' => 'alice', 'size_bytes' => 7_340_032]])]);
        $alice = $this->site('alice');
        $this->db($alice, 'alice_app', 'postgresql');
        $this->db($this->site('bobby'), 'bobby_wp');

        $this->actingAs($alice)->get(route('sites'))->assertOk()
            ->assertSee('alice_app')->assertSee('port 5432')->assertSee('7 MB')->assertDontSee('bobby_wp');
    }

    public function test_delete_needs_the_typed_name_and_queues_a_dump_and_drop(): void
    {
        Queue::fake();
        $this->fakeAgent(['agent/v1/databases/delete' => Http::response(['status' => 'planned', 'backup' => '/var/lib/mycpanel/backups/databases/mysql-shop_wp-x.sql.gz',
            'steps' => ['dump shop_wp to /var/lib/mycpanel/backups/databases/mysql-shop_wp-x.sql.gz (kept: newest 3)', 'drop database shop_wp (disconnects open sessions)', 'drop login shop_wp']])]);
        $db = $this->db($this->site('shop'));
        $admin = User::factory()->admin()->create();

        $c = $this->page($admin)->call('confirmDelete', $db->id)->assertSee('dump shop_wp');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/delete') && $r['dry_run'] === true);
        $c->set('confirmText', 'shop')->call('delete')->assertHasErrors('confirmText');
        Queue::assertNothingPushed();
        $c->set('confirmText', 'shop_wp')->call('delete')->assertHasNoErrors();

        $this->assertSame(DatabaseStatus::Deleting, $db->fresh()->status);
        Queue::assertPushed(DeleteDatabase::class, fn ($j) => $j->actorId === $admin->id);
    }

    public function test_delete_job_outcomes(): void
    {
        Http::fake(['agent/v1/databases/delete' => Http::sequence()
            ->push(['status' => 'deleted', 'backup' => '/bak/mysql-shop_ok-1.sql.gz'])
            ->push(['error' => 'mysql database shop_gone is not managed by mycpanel'], 404)
            ->push(['error' => 'the change failed and was rolled back', 'detail' => 'step 1 (dump shop_bad): mysqldump failed: disk full'], 500)
            ->push(['error' => 'the database server returned an error', 'detail' => "Can't connect"], 502)]);
        $owner = $this->site('shop');
        $make = function ($name) use ($owner) {
            $d = $this->db($owner, $name);
            $d->forceFill(['status' => DatabaseStatus::Deleting])->save();

            return $d;
        };

        $ok = $make('shop_ok');
        DeleteDatabase::dispatchSync($ok->id);
        $this->assertNull($ok->fresh());
        $this->assertSame('/bak/mysql-shop_ok-1.sql.gz', AuditLog::where('event', 'database.deleted')->first()->metadata['backup']);

        $gone = $make('shop_gone');
        DeleteDatabase::dispatchSync($gone->id);
        $this->assertNull($gone->fresh(), '404: already gone');

        foreach (['shop_bad', 'shop_down'] as $name) {
            $d = $make($name);
            try {
                (new DeleteDatabase($d->id))->handle(app(AgentClient::class));
                $this->fail('5xx must be retried');
            } catch (AgentException) {
            }
            $this->assertSame(DatabaseStatus::Deleting, $d->fresh()->status);
            (new DeleteDatabase($d->id))->failed(new AgentException('x', 500, null, ['error' => 'gave up', 'detail' => 'disk full']));
            $this->assertSame(DatabaseStatus::Active, $d->fresh()->status, 'nothing was dropped: back to active');
            $this->assertStringContainsString('disk full', $d->fresh()->last_error);
        }
    }

    private function assertPasswordNowhereInTheDatabase(string $pw): void
    {
        foreach (['hosted_databases', 'audit_logs', 'jobs'] as $table) {
            foreach (DB::table($table)->get() as $row) {
                $this->assertStringNotContainsString($pw, json_encode($row), "password stored in $table");
            }
        }
    }
}
