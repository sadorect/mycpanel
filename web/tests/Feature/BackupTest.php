<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Jobs\RunBackup;
use App\Models\AuditLog;
use App\Models\BackupRun;
use App\Models\BackupSchedule;
use App\Models\Domain;
use App\Models\User;
use App\Services\Agent\AgentClient;
use GuzzleHttp\Promise\PromiseInterface;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Tests\TestCase;

class BackupTest extends TestCase
{
    use RefreshDatabase;

    private const ID = '20261210-030000';

    private function site(?User $owner = null, string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => ($owner ?? User::factory()->create())->id, 'system_user' => $user]);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function manifest(string $domain = 'shop.com'): array
    {
        return ['id' => self::ID, 'domain' => $domain, 'user' => 'shop', 'created_at' => '2026-12-10T03:00:00Z', 'size_bytes' => 4096,
            'files' => ['file' => 'files.tar.gz', 'size' => 3000, 'sha256' => str_repeat('a', 64)],
            'databases' => [['engine' => 'mysql', 'name' => 'shop_wp', 'file' => 'db-mysql-shop_wp.sql.gz', 'size' => 1096, 'sha256' => str_repeat('b', 64)]]];
    }

    /** @param  array<string, callable|array>  $routes  "METHOD path" => response body or fn(Request) */
    private function agent(array $routes = []): void
    {
        $routes += [
            'GET /v1/backups/destinations' => ['local' => '/var/lib/mycpanel/backups/sites', 's3' => null],
            'GET /v1/backups' => fn () => ['backups' => [$this->manifest()]],
            'POST /v1/backups' => fn (Request $r) => $r['dry_run']
                ? ['status' => 'planned', 'steps' => ['archive /home/shop/domains/shop.com as shop (logs excluded)', 'dump mysql database shop_wp'], 'estimated_bytes' => 5000]
                : ['status' => 'done', 'id' => self::ID, 'manifest' => $this->manifest(), 'warnings' => [], 'location' => '/var/lib/x/'],
            'POST /v1/backups/restore' => fn (Request $r) => $r['dry_run']
                ? ['status' => 'planned', 'steps' => ['verified 2 file(s)', 'unpack the files'], 'archive' => ['files' => 12, 'bytes' => 3000, 'has_web_dir' => true], 'current_bytes' => 9000, 'databases' => [['engine' => 'mysql', 'name' => 'shop_wp', 'bytes' => 1096]], 'warnings' => []]
                : ['status' => 'restored', 'safety_copy' => '/home/shop/domains/.shop.com.pre-restore-20261210-120000'],
        ];
        Http::fake(function (Request $r) use ($routes) {
            $key = $r->method().' '.parse_url($r->url(), PHP_URL_PATH);
            if (! isset($routes[$key])) {
                return Http::response(['error' => 'unexpected '.$key], 500);
            }
            $res = is_callable($routes[$key]) ? $routes[$key]($r) : $routes[$key];

            return $res instanceof PromiseInterface ? $res : Http::response($res);
        });
    }

    public function test_owner_backs_up_now_and_the_job_records_the_result(): void
    {
        $owner = User::factory()->create();
        $site = $this->site($owner);
        $this->site(null, 'other');
        $this->agent();

        $c = Livewire::actingAs($owner)->test('pages::backups')
            ->assertSee('shop.com')->assertDontSee('other.com')
            ->assertSee('Files')->assertSee('shop_wp')
            ->call('previewBackup')->assertSee('dump mysql database shop_wp')
            ->set('keep', 61)->call('startBackup')->assertHasErrors('keep') // owners: at most max_keep
            ->set('keep', 5)->call('startBackup')->assertHasNoErrors();

        $run = BackupRun::sole();
        $this->assertSame(['done', self::ID, 4096], [$run->status, $run->backup_id, $run->size_bytes]);
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/backups') && $r->method() === 'POST' && ! $r['dry_run'] && $r['keep'] === 5 && $r['databases'] === null);
        $this->assertSame(1, AuditLog::where('event', 'backup.completed')->count());

        // someone else's site
        $c->set('site', Domain::where('domain', 'other.com')->value('id'))->assertForbidden();
    }

    public function test_files_only_backup_sends_no_databases(): void
    {
        $this->site();
        $this->agent();
        Livewire::actingAs(User::factory()->admin()->create())->test('pages::backups')
            ->set('includeDatabases', false)->call('startBackup');
        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && str_ends_with($r->url(), '/v1/backups') && $r['databases'] === []);
    }

    public function test_busy_agent_releases_and_failures_are_recorded(): void
    {
        $site = $this->site();
        $run = BackupRun::create(['domain_id' => $site->id, 'kind' => 'backup', 'destination' => 'local']);
        $calls = 0;
        $this->agent(['POST /v1/backups' => function () use (&$calls) {
            return ++$calls === 1
                ? Http::response(['error' => 'another backup or restore is running'], 409)
                : Http::response(['error' => 'the change failed and was rolled back', 'detail' => 'dumping mysql database shop_wp: mysqldump failed: Access denied'], 500);
        }]);
        $job = (new RunBackup($run->id, 7))->withFakeQueueInteractions();
        $job->handle(app(AgentClient::class));
        $job->assertReleased(120);
        $this->assertSame('queued', $run->fresh()->status);

        RunBackup::dispatch($run->id, 7);
        $run->refresh();
        $this->assertSame('failed', $run->status);
        $this->assertStringContainsString('Access denied', $run->error);
        $this->assertSame(1, AuditLog::where('event', 'backup.failed')->count());
    }

    public function test_restore_is_checked_first_and_needs_the_domain_typed(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $this->agent();

        $c = Livewire::actingAs($owner)->test('pages::backups')
            ->call('openRestore', self::ID)
            ->assertSet('restoreFiles', true)->assertSet('restoreDbs', ['mysql:shop_wp'])
            ->set('restoreDbs', [])
            ->call('previewRestore')
            ->assertSee('12 files');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/restore') && $r['dry_run'] && $r['files'] === true && $r['databases'] === []);
        Http::assertNotSent(fn (Request $r) => str_ends_with($r->url(), '/restore') && ! $r['dry_run']);

        $c->call('applyRestore')->assertHasErrors('confirmDomain');
        $c->set('confirmDomain', 'shop.com')->call('applyRestore')->assertHasNoErrors();
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/restore') && ! $r['dry_run'] && $r['id'] === self::ID && $r['databases'] === []);
        $restore = BackupRun::where('kind', 'restore')->latest('id')->first();
        $this->assertSame('done', $restore->status);
        $this->assertStringContainsString('pre-restore', $restore->details['safety_copy']);
        $this->assertSame(1, AuditLog::where('event', 'backup.restored')->count());
    }

    public function test_mail_and_dns_are_listed_and_restored_only_when_chosen(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $mf = $this->manifest() + [
            'mail' => ['config' => ['file' => 'mail.json', 'size' => 900, 'sha256' => str_repeat('c', 64)], 'folder' => ['file' => 'mail.tar.gz', 'size' => 2048, 'sha256' => str_repeat('d', 64)], 'mailboxes' => 2],
            'zones' => [['domain' => 'shop.com', 'records' => 3, 'file' => 'zone-shop.com.json', 'size' => 300, 'sha256' => str_repeat('e', 64)]],
        ];
        $this->agent([
            'GET /v1/backups' => fn () => ['backups' => [$mf]],
            'POST /v1/backups/restore' => fn (Request $r) => $r['dry_run']
                ? ['status' => 'planned', 'steps' => ['verified 3 file(s)'], 'mail_archive' => ['files' => 41, 'bytes' => 9000], 'zones' => ['shop.com'], 'warnings' => []]
                : ['status' => 'restored'],
        ]);

        $c = Livewire::actingAs($owner)->test('pages::backups')
            ->assertSee('Mail: 2 mailboxes')->assertSee('DNS: shop.com')
            ->call('openRestore', self::ID)
            ->assertSet('restoreMail', false)->assertSet('restoreDns', false) // replaced as a whole: never chosen by default
            ->assertSee('the mailboxes, their mail')
            ->set('restoreFiles', false)->set('restoreDbs', [])
            ->call('previewRestore')->assertHasErrors('restoreFiles')
            ->set('restoreMail', true)->set('restoreDns', true)
            ->call('previewRestore')->assertHasNoErrors()
            ->assertSee('41 messages and files')->assertSee('the records of shop.com');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/restore') && $r['dry_run'] && $r['mail'] === true && $r['dns'] === true && $r['files'] === false);

        $c->set('confirmDomain', 'shop.com')->call('applyRestore');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/restore') && ! $r['dry_run'] && $r['mail'] === true && $r['dns'] === true);
        $log = AuditLog::where('event', 'backup.restored')->sole();
        $this->assertTrue($log->metadata['mail']);
        $this->assertTrue($log->metadata['dns']);
    }

    public function test_a_refused_check_shows_why(): void
    {
        $this->site();
        $this->agent(['POST /v1/backups/restore' => Http::response(['error' => 'backup 20261210-030000 is damaged: files.tar.gz does not match its checksum'], 500)]);
        Livewire::actingAs(User::factory()->admin()->create())->test('pages::backups')
            ->call('openRestore', self::ID)->call('previewRestore')
            ->assertSee('does not match its checksum')
            ->call('applyRestore')->assertStatus(422);
        $this->assertSame(0, AuditLog::where('event', 'backup.restore_failed')->count());
    }

    public function test_only_admins_delete_backups(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $this->agent(['POST /v1/backups/delete' => ['status' => 'deleted']]);
        Livewire::actingAs($owner)->test('pages::backups')->call('confirmDelete', self::ID)->assertForbidden();
        Livewire::actingAs(User::factory()->admin()->create())->test('pages::backups')
            ->call('confirmDelete', self::ID)->call('deleteBackup');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/backups/delete') && $r['id'] === self::ID);
        $this->assertSame(1, AuditLog::where('event', 'backup.deleted')->count());
    }

    public function test_download_streams_from_the_agent_for_the_owner_only(): void
    {
        $owner = User::factory()->create();
        $site = $this->site($owner);
        $this->agent();
        $mock = \Mockery::mock(app(AgentClient::class))->makePartial();
        $this->instance(AgentClient::class, $mock);
        tap($mock, function ($m) {
            $m->shouldReceive('streamBackupFile')->andReturnUsing(function ($d, $id, $dest, $file, $write) {
                $write('chunk1-');
                $write('chunk2');

                return true;
            });
        });
        $url = route('backups.download', [$site, self::ID, 'destination' => 'local', 'file' => 'db-mysql-shop_wp.sql.gz']);

        $res = $this->actingAs($owner)->get($url);
        $res->assertOk()->assertHeader('Content-Length', '1096');
        $this->assertSame('chunk1-chunk2', $res->streamedContent());
        $this->assertStringContainsString('shop.com-'.self::ID.'-db-mysql-shop_wp.sql.gz', $res->headers->get('Content-Disposition'));

        $this->actingAs(User::factory()->create())->get($url)->assertForbidden();
        $this->actingAs($owner)->get(route('backups.download', [$site, self::ID, 'file' => '../../etc/passwd']))->assertNotFound();
        $this->actingAs($owner)->get(route('backups.download', [$site, self::ID, 'file' => 'db-mysql-nope.sql.gz']))->assertNotFound();
        $this->assertSame(1, AuditLog::where('event', 'backup.downloaded')->count());
    }

    public function test_schedules_run_when_due_once_per_slot(): void
    {
        $a = $this->site(null, 'shop');
        $b = $this->site(null, 'blog');
        Carbon::setTestNow('2026-12-09 12:00:00');
        $daily = BackupSchedule::create(['frequency' => 'daily', 'hour' => 3, 'keep' => 7]);
        $weekly = BackupSchedule::create(['domain_id' => $a->id, 'frequency' => 'weekly', 'weekday' => 0, 'hour' => 2, 'keep' => 4, 'include_databases' => false]);
        $this->agent();

        Carbon::setTestNow('2026-12-10 02:59:00'); // Thursday
        $this->artisan('mycpanel:run-backup-schedules')->assertSuccessful();
        $this->assertSame(0, BackupRun::count());

        Carbon::setTestNow('2026-12-10 03:04:00');
        $this->artisan('mycpanel:run-backup-schedules');
        $this->assertSame(2, BackupRun::where('schedule_id', $daily->id)->count(), 'both sites');
        $this->artisan('mycpanel:run-backup-schedules');
        $this->assertSame(2, BackupRun::count(), 'once per slot');

        Carbon::setTestNow('2026-12-13 02:00:00'); // Sunday 02:00
        $this->artisan('mycpanel:run-backup-schedules');
        $this->assertSame(1, BackupRun::where('schedule_id', $weekly->id)->count());
        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && str_ends_with($r->url(), '/v1/backups') && $r['keep'] === 4 && $r['databases'] === [] && $r['domain'] === 'shop.com');
        $this->assertSame('Weekly on Sunday at 02:00', $weekly->describe());
    }

    public function test_admin_sets_the_s3_destination_and_schedules(): void
    {
        $admin = User::factory()->admin()->create();
        $this->agent([
            'POST /v1/backups/destinations' => fn (Request $r) => $r['s3']['secret_key'] === 'bad-secret-key'
                ? Http::response(['error' => 'the bucket could not be used: S3 PUT x: SignatureDoesNotMatch'], 400)
                : Http::response(['local' => '/x', 's3' => ['bucket' => 'bkt', 'region' => 'eu-west-2', 'access_key' => 'AKIA******1234']]),
        ]);
        $c = Livewire::actingAs($admin)->test('pages::admin.backups')
            ->set('bucket', 'bkt')->set('region', 'eu-west-2')->set('accessKey', 'AKIAEXAMPLE1234')->set('secretKey', 'bad-secret-key')
            ->call('saveDestination')->assertSee('SignatureDoesNotMatch');
        $c->set('secretKey', 'good-secret-key')->call('saveDestination')->assertSet('s3Error', null);
        $this->assertStringNotContainsString('secret-key', AuditLog::all()->toJson());

        $c->call('editSchedule')->set('frequency', 'weekly')->set('weekday', 1)->set('hour', 4)->set('keep', 10)->call('saveSchedule')->assertHasNoErrors();
        $this->assertSame('Weekly on Monday at 04:00', BackupSchedule::sole()->describe());
        $c->call('editSchedule')->set('destination', 's3')->call('saveSchedule')->assertHasErrors('destination'); // S3 not configured per the agent

        Livewire::actingAs(User::factory()->create())->test('pages::admin.backups')->assertForbidden();
    }
}
