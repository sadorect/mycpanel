<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Hosting\PlanLimits;
use App\Hosting\StagingConfig;
use App\Jobs\ConfigureHttps;
use App\Jobs\CreateStaging;
use App\Jobs\DeleteStaging;
use App\Jobs\PushStaging;
use App\Models\BackupRun;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Models\Plan;
use App\Models\SiteDeploy;
use App\Models\SiteStaging;
use App\Models\User;
use App\Services\Agent\AgentClient;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Queue;
use Livewire\Livewire;
use Tests\TestCase;

/** Staging copies (step 28). */
class StagingTest extends TestCase
{
    use RefreshDatabase;

    private const WP_CONFIG = "<?php\ndefine( 'DB_NAME', 'shop_wp' );\ndefine( 'DB_USER', 'shop_wp' );\ndefine( 'DB_PASSWORD', 'Live-Pass-1' );\ndefine('WP_HOME', 'https://shop.com');\n\$table_prefix = 'wp_';\n";

    /** @var list<array{0: string, 1: string, 2: array}> method, path, body */
    private array $sent = [];

    /** @var array<string, string> files on the "server", by home-relative path */
    private array $files = [];

    private function site(User $owner, string $domain = 'shop.com', string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $domain, 'owner_id' => $owner->id, 'system_user' => $user, 'php_version' => '8.4']);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    /** A fake agent; $fail maps "METHOD /path" to an error answer. */
    private function agent(array $fail = [], bool $zone = false): void
    {
        Http::fake(function (Request $r) use ($fail, $zone) {
            $path = parse_url($r->url(), PHP_URL_PATH);
            parse_str((string) parse_url($r->url(), PHP_URL_QUERY), $q);
            $key = $r->method().' '.$path;
            $this->sent[] = [$r->method(), $path, $r->method() === 'GET' ? $q : (json_decode($r->body(), true) ?: $q)];
            if (isset($fail[$key])) {
                return Http::response(['error' => $fail[$key]], 400);
            }

            return match ($key) {
                'GET /v1/domains' => Http::response([['domain' => 'shop.com', 'rules' => ['canonical' => 'www']],
                    ['domain' => 'staging.shop.com', 'rules' => ['protected' => [['path' => '/', 'realm' => 'x', 'users' => [['name' => 'staging']]]], 'redirects' => [['from' => '/a', 'to' => '/b', 'code' => 301, 'prefix' => false]]]]]),
                'POST /v1/domains' => Http::response(['status' => 'created']),
                'POST /v1/databases' => Http::response(['status' => 'created', 'password' => 'StgPass'.count($this->sent)]),
                'POST /v1/backups/copy' => Http::response(['status' => ($r['dry_run'] ?? false) ? 'planned' : 'copied', 'steps' => ['archive it', 'swap it in'], 'warnings' => []]),
                'GET /v1/files/read' => isset($this->files[$q['path']]) ? Http::response($this->files[$q['path']], 200, ['X-Mtime' => '1']) : Http::response(['error' => 'not found'], 404),
                'POST /v1/files/write' => (function () use ($q, $r) {
                    $this->files[$q['path']] = $r->body();

                    return Http::response(['status' => 'written']);
                })(),
                'POST /v1/domains/rules' => Http::response(['status' => 'updated']),
                'GET /v1/dns/zone' => $zone ? Http::response(['domain' => 'shop.com', 'records' => [['id' => 'a1', 'name' => '@', 'type' => 'A', 'value' => '203.0.113.5', 'ttl' => 0]]]) : Http::response(['error' => 'not hosted'], 404),
                'POST /v1/dns/records' => Http::response(['status' => 'updated']),
                'GET /v1/backups' => Http::response(['backups' => [['id' => 'a'], ['id' => 'b']]]),
                'POST /v1/backups' => Http::response(['status' => 'done', 'id' => '20261212-100000', 'manifest' => ['size_bytes' => 1234]]),
                'POST /v1/databases/delete', 'POST /v1/domains/delete' => Http::response(['status' => 'deleted']),
                default => Http::response(['error' => 'unexpected '.$key], 500),
            };
        });
    }

    private function sentTo(string $method, string $path): array
    {
        return array_values(array_map(fn ($s) => $s[2], array_filter($this->sent, fn ($s) => $s[0] === $method && $s[1] === $path)));
    }

    public function test_config_rewriting(): void
    {
        $dbs = ['shop_wp' => ['name' => 'shop_wp_stg', 'password' => 'StgPass1']];
        $hosts = ['www.shop.com' => 'staging.shop.com', 'shop.com' => 'staging.shop.com'];
        $wp = StagingConfig::rewrite('public_html/wp-config.php', self::WP_CONFIG, $dbs, $hosts);
        $this->assertStringContainsString("define( 'DB_NAME', 'shop_wp_stg' );", $wp);
        $this->assertStringContainsString("define( 'DB_USER', 'shop_wp_stg' );", $wp);
        $this->assertStringContainsString("define( 'DB_PASSWORD', 'StgPass1' );", $wp);
        $this->assertStringContainsString("'https://staging.shop.com'", $wp);
        $this->assertSame('shop_wp', StagingConfig::databaseOf('wp-config.php', 'define("DB_NAME", "shop_wp");'));
        // another database: only the address changes
        $this->assertStringContainsString("'DB_NAME', 'shop_wp'", StagingConfig::rewrite('wp-config.php', self::WP_CONFIG, ['other' => $dbs['shop_wp']], $hosts));
        $this->assertNull(StagingConfig::rewrite('wp-config.php', "<?php define('DB_NAME', 'x');", $dbs, $hosts));

        $env = "APP_URL=https://shop.com\nDB_CONNECTION=mysql\nDB_DATABASE=\"shop_wp\"\nDB_USERNAME=shop_wp # main login\nDB_PASSWORD='Live Pass'\nMAIL_FROM=hi@shop.com\nOTHER=https://shop.com.example.org\n";
        $this->assertSame("APP_URL=https://staging.shop.com\nDB_CONNECTION=mysql\nDB_DATABASE=shop_wp_stg\nDB_USERNAME=shop_wp_stg\nDB_PASSWORD=StgPass1\nMAIL_FROM=hi@shop.com\nOTHER=https://shop.com.example.org\n",
            StagingConfig::rewrite('public_html/.env', $env, $dbs, $hosts));
        $this->assertSame('shop_wp', StagingConfig::databaseOf('.env', $env));

        $this->assertSame(['public_html/public/wp-config.php', 'public_html/public/.env', 'public_html/wp-config.php', 'public_html/.env', 'wp-config.php', '.env'], StagingConfig::candidates('public'));
        $this->assertSame(['public_html/wp-config.php', 'public_html/.env', 'wp-config.php', '.env'], StagingConfig::candidates(''));

        HostedDatabase::create(['engine' => 'mysql', 'name' => 'shop_wp_stg', 'system_user' => 'shop']);
        $this->assertSame('shop_wp_stg2', StagingConfig::databaseName('shop_wp'));
        $this->assertSame('averyveryverylongname_wordpr_stg', StagingConfig::databaseName('averyveryverylongname_wordpress1'));
    }

    public function test_owner_requests_a_copy_of_own_sites_only(): void
    {
        Queue::fake();
        $owner = User::factory()->create();
        $live = $this->site($owner);
        $this->site(User::factory()->create(), 'other.com', 'other');
        HostedDatabase::create(['engine' => 'mysql', 'name' => 'shop_wp', 'owner_id' => $owner->id, 'system_user' => 'shop']);
        HostedDatabase::create(['engine' => 'mysql', 'name' => 'shop_logs', 'owner_id' => $owner->id, 'system_user' => 'shop']);
        $this->files['/domains/shop.com/public_html/wp-config.php'] = self::WP_CONFIG;
        $this->agent();

        $this->actingAs($owner)->get(route('staging'))->assertOk()->assertSee('shop.com')->assertDontSee('other.com');
        Livewire::actingAs($owner)->test('pages::staging')->set('site', 'other.com')->assertForbidden();
        Livewire::actingAs($owner)->test('pages::staging')->set('label', 'www')->call('create')->assertHasErrors('label');
        Livewire::actingAs($owner)->test('pages::staging')->set('label', 'bad_label')->call('create')->assertHasErrors('label');
        // the database the config uses is ticked; a foreign one cannot be smuggled in
        Livewire::actingAs($owner)->test('pages::staging')->assertSet('copyDatabases', ['mysql:shop_wp'])->assertSet('pushHost', 'www.shop.com')
            ->set('copyDatabases', ['mysql:other_db'])->call('create')->assertForbidden();

        Livewire::actingAs($owner)->test('pages::staging')->call('create')->assertHasNoErrors();
        $st = SiteStaging::sole();
        $this->assertSame(['staging.shop.com', 'creating', [['engine' => 'mysql', 'live' => 'shop_wp']], $live->id], [$st->host, $st->status, $st->databases, $st->domain_id]);
        Queue::assertPushed(CreateStaging::class, fn ($j) => $j->stagingId === $st->id);
        // one at a time
        Livewire::actingAs($owner)->test('pages::staging')->set('label', 'dev')->call('create')->assertHasErrors('label');
    }

    public function test_the_plan_must_allow_the_site_and_its_databases(): void
    {
        Queue::fake();
        $this->agent();
        $owner = User::factory()->create();
        $owner->forceFill(['plan_id' => Plan::create(['name' => 'Tiny', 'max_sites' => 1])->id])->save();
        $this->site($owner);
        Livewire::actingAs($owner)->test('pages::staging')->call('create')->assertHasErrors('label');
        $this->assertSame(0, SiteStaging::count());
    }

    private function runCreate(SiteStaging $st): void
    {
        app(CreateStaging::class, ['stagingId' => $st->id])->handle(app(AgentClient::class), app(PlanLimits::class));
    }

    public function test_the_job_makes_the_copy(): void
    {
        Queue::fake([ConfigureHttps::class]);
        $owner = User::factory()->create();
        $live = $this->site($owner);
        $live->forceFill(['https' => true])->save();
        HostedDatabase::create(['engine' => 'mysql', 'name' => 'shop_wp', 'owner_id' => $owner->id, 'system_user' => 'shop']);
        $this->files['/domains/staging.shop.com/public_html/wp-config.php'] = self::WP_CONFIG;
        $this->agent(zone: true);
        $st = SiteStaging::create(['domain_id' => $live->id, 'owner_id' => $owner->id, 'requested_by' => $owner->id, 'host' => 'staging.shop.com',
            'databases' => [['engine' => 'mysql', 'live' => 'shop_wp']]]);

        $this->runCreate($st);

        $st->refresh();
        $this->assertSame('ready', $st->status, (string) $st->error);
        $copy = Domain::where('domain', 'staging.shop.com')->sole();
        $this->assertSame(['shop', $owner->id, '8.4', DomainStatus::Active], [$copy->system_user, $copy->owner_id, $copy->php_version, $copy->status]);
        $this->assertSame($copy->id, $st->staging_domain_id);
        $this->assertSame([['engine' => 'mysql', 'live' => 'shop_wp', 'staging' => 'shop_wp_stg']], $st->databases);
        $this->assertTrue(HostedDatabase::where('name', 'shop_wp_stg')->where('owner_id', $owner->id)->exists());

        $copyCall = $this->sentTo('POST', '/v1/backups/copy')[0];
        $this->assertSame(['shop.com', 'staging.shop.com', true], [$copyCall['from'], $copyCall['to'], $copyCall['files']]);
        $this->assertSame([['engine' => 'mysql', 'from' => 'shop_wp', 'to' => 'shop_wp_stg']], $copyCall['databases']);
        $this->assertSame([['from' => 'www.shop.com', 'to' => 'staging.shop.com'], ['from' => 'shop.com', 'to' => 'staging.shop.com']], $copyCall['hosts']);

        $config = $this->files['/domains/staging.shop.com/public_html/wp-config.php'];
        $this->assertStringContainsString("'DB_NAME', 'shop_wp_stg'", $config);
        $this->assertMatchesRegularExpression("/'DB_PASSWORD', 'StgPass\\d+'/", $config);
        $this->assertSame(['public_html/wp-config.php'], $st->config_files);

        $rules = $this->sentTo('POST', '/v1/domains/rules')[0];
        $this->assertSame('staging.shop.com', $rules['domain']);
        $this->assertSame('/', $rules['rules']['protected'][0]['path']);
        // the zone got the copy's address
        $records = $this->sentTo('POST', '/v1/dns/records')[0]['records'];
        $this->assertContains(['id' => '', 'name' => 'staging', 'type' => 'A', 'value' => '203.0.113.5', 'ttl' => 0], $records);
        $this->assertTrue($st->dns_record);
        Queue::assertPushed(ConfigureHttps::class, fn ($j) => $j->domainId === $copy->id && $j->enable && ! $j->www);

        // the password: encrypted, shown once
        $this->assertStringNotContainsString($rules['rules']['protected'][0]['users'][0]['password'], (string) DB::table('site_stagings')->value('auth_password'));
        Livewire::actingAs($owner)->test('pages::staging')->call('reveal')
            ->assertSet('revealed.password', $rules['rules']['protected'][0]['users'][0]['password']);
        $this->assertNull($st->fresh()->auth_password);
        Livewire::actingAs($owner)->test('pages::staging')->call('reveal')->assertNotFound();
        // a new one keeps the copy's other rules
        Livewire::actingAs($owner)->test('pages::staging')->call('newPassword')->assertSet('revealed.user', 'staging');
        $again = last($this->sentTo('POST', '/v1/domains/rules'));
        $this->assertSame('/a', $again['rules']['redirects'][0]['from']);
        $this->assertNotEmpty($again['rules']['protected'][0]['users'][0]['password']);
    }

    public function test_a_failed_copy_takes_everything_away(): void
    {
        $owner = User::factory()->create();
        $live = $this->site($owner);
        HostedDatabase::create(['engine' => 'mysql', 'name' => 'shop_wp', 'owner_id' => $owner->id, 'system_user' => 'shop']);
        $this->agent(['POST /v1/backups/copy' => 'dumping mysql database shop_wp: mysqldump failed']);
        $st = SiteStaging::create(['domain_id' => $live->id, 'owner_id' => $owner->id, 'host' => 'staging.shop.com',
            'databases' => [['engine' => 'mysql', 'live' => 'shop_wp']]]);

        $this->runCreate($st);

        $st->refresh();
        $this->assertSame('failed', $st->status);
        $this->assertStringContainsString('mysqldump failed', $st->error);
        $this->assertSame('shop_wp_stg', $this->sentTo('POST', '/v1/databases/delete')[0]['name']);
        $this->assertSame('staging.shop.com', $this->sentTo('POST', '/v1/domains/delete')[0]['domain']);
        $this->assertFalse(Domain::where('domain', 'staging.shop.com')->exists());
        $this->assertFalse(HostedDatabase::where('name', 'shop_wp_stg')->exists());
        Livewire::actingAs($owner)->test('pages::staging')->assertSee('mysqldump failed')->call('dismiss');
        $this->assertSame(0, SiteStaging::count());
    }

    public function test_a_git_site_gets_its_databases_copied_only(): void
    {
        Queue::fake([ConfigureHttps::class]);
        $owner = User::factory()->create();
        $live = $this->site($owner);
        SiteDeploy::forceCreate(['domain_id' => $live->id, 'repo' => 'git@example.com:a/b.git', 'branch' => 'main', 'hook_id' => 'h1', 'webhook_secret' => 's']);
        $this->agent();
        $st = SiteStaging::create(['domain_id' => $live->id, 'owner_id' => $owner->id, 'host' => 'staging.shop.com', 'databases' => []]);

        $this->runCreate($st);

        $this->assertSame('ready', $st->fresh()->status);
        $this->assertFalse($this->sentTo('POST', '/v1/backups/copy')[0]['files']);
        $this->assertStringContainsString('published from Git', implode(' ', $st->fresh()->notes));
    }

    private function readyCopy(User $owner): SiteStaging
    {
        $live = $this->site($owner);
        $copy = $this->site($owner, 'staging.shop.com');
        HostedDatabase::create(['engine' => 'mysql', 'name' => 'shop_wp', 'owner_id' => $owner->id, 'system_user' => 'shop']);
        HostedDatabase::create(['engine' => 'mysql', 'name' => 'shop_wp_stg', 'owner_id' => $owner->id, 'system_user' => 'shop']);
        $st = SiteStaging::create(['domain_id' => $live->id, 'owner_id' => $owner->id, 'host' => 'staging.shop.com',
            'databases' => [['engine' => 'mysql', 'live' => 'shop_wp', 'staging' => 'shop_wp_stg']]]);
        $st->forceFill(['status' => 'ready', 'staging_domain_id' => $copy->id, 'config_files' => ['public_html/wp-config.php'], 'auth_user' => 'staging', 'dns_record' => true])->save();

        return $st;
    }

    public function test_pushing_back_after_a_preview_with_a_backup_first(): void
    {
        Queue::fake();
        $owner = User::factory()->create();
        $st = $this->readyCopy($owner);
        $this->agent();

        // the copy is not offered as a site of its own
        $page = Livewire::actingAs($owner)->test('pages::staging')->assertSet('site', 'shop.com')
            ->assertViewHas('sites', fn ($sites) => $sites->all() === ['shop.com']);

        $page->call('startPush')->assertSet('pushDatabases', ['shop_wp'])->assertSet('pushFiles', true)
            ->set('confirmDomain', 'shop.com')->call('push')->assertHasErrors('confirmDomain');
        Livewire::actingAs($owner)->test('pages::staging')->set('pushHost', 'evil.com')->call('previewPush')->assertForbidden();
        $page->set('pushHost', 'shop.com')->call('previewPush')->assertSee('swap it in')
            ->set('confirmDomain', 'nope')->call('push')->assertHasErrors('confirmDomain')
            ->set('confirmDomain', 'shop.com')->call('push')->assertHasNoErrors();
        $dry = $this->sentTo('POST', '/v1/backups/copy')[0];
        $this->assertSame(['staging.shop.com', 'shop.com', true, ['public_html/wp-config.php']], [$dry['from'], $dry['to'], $dry['dry_run'], $dry['keep_files']]);
        $this->assertSame('pushing', $st->fresh()->status);
        Queue::assertPushed(PushStaging::class, fn ($j) => $j->files && $j->databases === ['shop_wp'] && $j->liveHost === 'shop.com');

        $this->sent = [];
        app(PushStaging::class, ['stagingId' => $st->id, 'files' => true, 'databases' => ['shop_wp'], 'liveHost' => 'shop.com', 'actorId' => $owner->id])
            ->handle(app(AgentClient::class));

        $backup = $this->sentTo('POST', '/v1/backups')[0];
        $this->assertSame(['shop.com', 'local', 7, [['engine' => 'mysql', 'name' => 'shop_wp']]], [$backup['domain'], $backup['destination'], $backup['keep'], $backup['databases']]);
        $copy = $this->sentTo('POST', '/v1/backups/copy')[0];
        $this->assertSame([['engine' => 'mysql', 'from' => 'shop_wp_stg', 'to' => 'shop_wp']], $copy['databases']);
        $this->assertSame([['from' => 'staging.shop.com', 'to' => 'shop.com']], $copy['hosts']);
        $this->assertSame(['public_html/wp-config.php'], $copy['keep_files']);
        $this->assertFalse($copy['dry_run']);
        // the backup came first
        $this->assertLessThan(array_search('/v1/backups/copy', array_column($this->sent, 1)), array_search('/v1/backups', array_column($this->sent, 1)));
        $st->refresh();
        $this->assertSame(['ready', '20261212-100000'], [$st->status, $st->last_push['backup']]);
        $this->assertNotNull($st->pushed_at);
        $this->assertSame(['done', '20261212-100000'], [BackupRun::sole()->status, BackupRun::sole()->backup_id]);
    }

    public function test_a_failed_push_leaves_the_copy_ready(): void
    {
        $owner = User::factory()->create();
        $st = $this->readyCopy($owner);
        $st->forceFill(['status' => 'pushing'])->save();
        $this->agent(['POST /v1/backups/copy' => 'loading shop_wp failed']);
        app(PushStaging::class, ['stagingId' => $st->id, 'files' => false, 'databases' => ['shop_wp'], 'liveHost' => 'shop.com'])->handle(app(AgentClient::class));
        $st->refresh();
        $this->assertSame('ready', $st->status);
        $this->assertStringContainsString('the live site is unchanged', $st->error);
        $this->assertArrayNotHasKey('pending_backup', $st->last_push ?? []);
    }

    public function test_deleting_the_copy(): void
    {
        Queue::fake();
        $owner = User::factory()->create();
        $st = $this->readyCopy($owner);
        $this->agent(zone: true);
        Livewire::actingAs(User::factory()->create())->test('pages::staging')->assertSet('site', '');

        Livewire::actingAs($owner)->test('pages::staging')->set('confirmDomain', 'shop.com')->call('remove')->assertHasErrors('confirmDomain')
            ->set('confirmDomain', 'staging.shop.com')->call('remove')->assertHasNoErrors();
        Queue::assertPushed(DeleteStaging::class);
        app(DeleteStaging::class, ['stagingId' => $st->id])->handle(app(AgentClient::class));

        $this->assertSame('shop_wp_stg', $this->sentTo('POST', '/v1/databases/delete')[0]['name']);
        $this->assertSame('staging.shop.com', $this->sentTo('POST', '/v1/domains/delete')[0]['domain']);
        $this->assertFalse(Domain::where('domain', 'staging.shop.com')->exists());
        $this->assertTrue(Domain::where('domain', 'shop.com')->exists());
        $this->assertFalse(HostedDatabase::where('name', 'shop_wp_stg')->exists());
        $this->assertTrue(HostedDatabase::where('name', 'shop_wp')->exists());
        $this->assertSame(0, SiteStaging::count());
    }
}
