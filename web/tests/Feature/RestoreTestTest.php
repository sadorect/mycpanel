<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Jobs\RunRestoreTest;
use App\Models\Alert;
use App\Models\BackupRun;
use App\Models\Domain;
use App\Models\PanelSetting;
use App\Models\RestoreTest;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Alerts\Alerts;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Notification;
use Illuminate\Support\Facades\Queue;
use Livewire\Livewire;
use Tests\TestCase;

/** Restore tests of the newest backups (step 30). */
class RestoreTestTest extends TestCase
{
    use RefreshDatabase;

    private array $verify = ['status' => 200, 'body' => []];

    protected function setUp(): void
    {
        parent::setUp();
        Notification::fake();
        Http::fake(function (Request $r) {
            return match (parse_url($r->url(), PHP_URL_PATH)) {
                '/v1/backups/verify' => Http::response($this->verify['body'], $this->verify['status']),
                '/v1/backups' => Http::response(['backups' => []]),
                '/v1/backups/destinations' => Http::response(['s3' => null]),
                default => Http::response(['error' => 'unexpected'], 500),
            };
        });
    }

    private function site(User $owner, string $domain = 'shop.com'): Domain
    {
        $d = Domain::create(['domain' => $domain, 'owner_id' => $owner->id, 'system_user' => explode('.', $domain)[0], 'php_version' => '8.4']);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function backedUp(Domain $d, string $dest = 'local'): void
    {
        $run = BackupRun::create(['domain_id' => $d->id, 'kind' => 'backup', 'destination' => $dest]);
        $run->forceFill(['status' => 'done'])->save();
    }

    private function runTest(RestoreTest $t): void
    {
        app(RunRestoreTest::class, ['testId' => $t->id])->handle(app(AgentClient::class), app(Alerts::class));
    }

    public function test_due_sites_are_queued_at_their_last_backup_destination(): void
    {
        Queue::fake();
        $owner = User::factory()->create();
        $a = $this->site($owner, 'a.com');
        $b = $this->site($owner, 'b.com');
        $this->site($owner, 'never.com');
        $this->backedUp($a, 'local');
        $this->backedUp($a, 's3');
        $this->backedUp($b);
        RestoreTest::create(['domain_id' => $b->id, 'destination' => 'local'])->forceFill(['status' => 'passed'])->save();

        $this->artisan('mycpanel:test-restores')->assertSuccessful();
        $this->assertSame([['a.com', 's3']], RestoreTest::with('domain')->where('status', 'queued')->get()->map(fn ($t) => [$t->domain->domain, $t->destination])->all());
        Queue::assertPushed(RunRestoreTest::class, 1);

        // not again while one is waiting; b again once a week has passed
        $this->travel(8)->days();
        $this->artisan('mycpanel:test-restores');
        Queue::assertPushed(RunRestoreTest::class, 2);
        $this->assertSame(1, RestoreTest::where('domain_id', $b->id)->where('status', 'queued')->count());

        PanelSetting::put('restore_test.days', '0');
        $this->travel(30)->days();
        RestoreTest::query()->update(['status' => 'passed']);
        $this->artisan('mycpanel:test-restores');
        Queue::assertPushed(RunRestoreTest::class, 2);
    }

    public function test_a_failed_test_alerts_the_owner_and_a_pass_resolves_it(): void
    {
        $owner = User::factory()->create();
        $d = $this->site($owner);
        $t = RestoreTest::create(['domain_id' => $d->id, 'destination' => 'local']);
        $this->verify['body'] = ['domain' => 'shop.com', 'id' => '20261212-030000', 'status' => 'failed', 'checks' => [
            ['item' => 'checksums', 'ok' => true, 'detail' => '3 file(s) match the manifest'],
            ['item' => 'mysql database shop_wp', 'ok' => false, 'detail' => 'mysql failed: ERROR 1064'],
        ]];
        $this->runTest($t);

        $t->refresh();
        $this->assertSame(['failed', '20261212-030000'], [$t->status, $t->backup_id]);
        $alert = Alert::open()->where('key', 'restore-test:shop.com')->sole();
        $this->assertSame($owner->id, $alert->owner_id);
        $this->assertStringContainsString('mysql database shop_wp: mysql failed: ERROR 1064', $alert->message);

        $this->verify['body'] = ['domain' => 'shop.com', 'id' => '20261213-030000', 'status' => 'passed', 'checks' => [['item' => 'checksums', 'ok' => true, 'detail' => 'ok']]];
        $this->runTest($t2 = RestoreTest::create(['domain_id' => $d->id, 'destination' => 'local']));
        $this->assertSame('passed', $t2->fresh()->status);
        $this->assertFalse(Alert::open()->where('key', 'restore-test:shop.com')->exists());
    }

    public function test_busy_agent_and_no_backup(): void
    {
        $d = $this->site(User::factory()->create());
        $t = RestoreTest::create(['domain_id' => $d->id, 'destination' => 'local']);
        $this->verify = ['status' => 409, 'body' => ['error' => 'another backup or restore is running']];
        $job = app(RunRestoreTest::class, ['testId' => $t->id])->withFakeQueueInteractions();
        $job->handle(app(AgentClient::class), app(Alerts::class));
        $job->assertReleased(120);
        $this->assertSame('queued', $t->fresh()->status);

        $this->verify = ['status' => 404, 'body' => ['error' => 'there is no backup of shop.com at local to test']];
        $this->runTest($t);
        $this->assertSame('none', $t->fresh()->status);
        $this->assertSame(0, Alert::count());
    }

    public function test_owner_starts_a_test_and_sees_the_checks(): void
    {
        Queue::fake();
        $owner = User::factory()->create();
        $d = $this->site($owner);
        $other = $this->site(User::factory()->create(), 'other.com');

        Livewire::actingAs($owner)->test('pages::backups')->assertSee('Not tested yet.')->call('testRestore');
        $t = RestoreTest::sole();
        $this->assertSame([$d->id, 'local', $owner->id], [$t->domain_id, $t->destination, $t->requested_by]);
        Queue::assertPushed(RunRestoreTest::class);
        Livewire::actingAs($owner)->test('pages::backups')->call('testRestore'); // one at a time
        $this->assertSame(1, RestoreTest::count());

        $t->forceFill(['status' => 'passed', 'backup_id' => '20261212-030000', 'finished_at' => now(),
            'checks' => [['item' => 'files', 'ok' => true, 'detail' => '12 files, 3 folders, 0 links, 4.0 KB unpacked as shop']]])->save();
        Livewire::actingAs($owner)->test('pages::backups')->assertSee('Passed')->assertSee('12 files, 3 folders');
        Livewire::actingAs($owner)->test('pages::backups')->set('site', $other->id)->assertForbidden();
    }

    public function test_admin_sets_how_often(): void
    {
        $admin = User::factory()->admin()->create();
        Livewire::actingAs($admin)->test('pages::admin.backups')->assertSet('testDays', 7)->set('testDays', 99)->call('saveRestoreTests')->assertHasErrors('testDays')
            ->set('testDays', 14)->call('saveRestoreTests')->assertHasNoErrors();
        $this->assertSame('14', PanelSetting::get('restore_test.days'));
        Livewire::actingAs(User::factory()->create())->test('pages::admin.backups')->assertForbidden();
    }
}
