<?php

namespace Tests\Feature;

use App\Jobs\RunBackup;
use App\Models\Alert;
use App\Models\BackupRun;
use App\Models\Domain;
use App\Models\User;
use App\Notifications\AlertNotification;
use App\Services\Agent\AgentException;
use App\Services\Alerts\Alerts;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Notification;
use Livewire\Livewire;
use Tests\TestCase;

class AlertsTest extends TestCase
{
    use RefreshDatabase;

    private array $agent = [];

    protected function setUp(): void
    {
        parent::setUp();
        Notification::fake();
        $this->agent = [
            'up' => true,
            'disks' => [['mount' => '/', 'total_bytes' => 100_000_000_000, 'free_bytes' => 50_000_000_000]],
            'services' => [['name' => 'nginx', 'active' => 'active', 'enabled' => 'enabled', 'exists' => true, 'policy' => ['critical' => true]],
                ['name' => 'redis-server', 'active' => 'inactive', 'enabled' => 'disabled', 'exists' => true, 'policy' => ['critical' => false]]],
            'accounts' => [['user' => 'shop', 'limits' => ['disk_mb' => 1000], 'usage' => ['disk_bytes' => 100 * 1024 * 1024]]],
        ];
        Http::fake(function (Request $r) {
            $path = parse_url($r->url(), PHP_URL_PATH);
            if (str_starts_with($r->url(), 'https://hooks.example.test')) {
                return Http::response('ok');
            }
            if (! $this->agent['up']) {
                return Http::response(['error' => 'unreachable'], 502);
            }

            return match ($path) {
                '/v1/health' => Http::response(['status' => 'ok']),
                '/v1/system/info' => Http::response(['hostname' => 'h', 'disks' => $this->agent['disks']]),
                '/v1/services/details' => Http::response($this->agent['services']),
                '/v1/limits' => Http::response(['defaults' => [], 'accounts' => $this->agent['accounts']]),
                default => Http::response(['error' => 'unexpected '.$path], 500),
            };
        });
    }

    public function test_disk_service_and_quota_problems_open_notify_once_and_resolve(): void
    {
        $admin = User::factory()->admin()->create();
        $owner = User::factory()->create();
        Domain::create(['domain' => 'shop.com', 'owner_id' => $owner->id, 'system_user' => 'shop']);

        $this->artisan('mycpanel:check-health')->assertSuccessful();
        $this->assertSame(0, Alert::count());

        $this->agent['disks'][0]['free_bytes'] = 8_000_000_000; // 92% used
        $this->agent['services'][0]['active'] = 'failed';
        $this->agent['services'][1]['active'] = 'inactive'; // disabled: fine
        $this->agent['accounts'][0]['usage']['disk_bytes'] = 950 * 1024 * 1024;
        $this->artisan('mycpanel:check-health')->assertSuccessful();

        $this->assertEqualsCanonicalizing(['disk:/', 'service:nginx', 'quota:shop'], Alert::open()->pluck('key')->all());
        $this->assertSame('warning', Alert::where('key', 'disk:/')->value('severity'));
        $this->assertSame('critical', Alert::where('key', 'service:nginx')->value('severity'));
        Notification::assertSentToTimes($admin, AlertNotification::class, 3);
        Notification::assertSentToTimes($owner, AlertNotification::class, 1); // only their account
        Notification::assertSentTo($owner, AlertNotification::class, fn ($n) => $n->alert->key === 'quota:shop'
            && str_contains($n->toMail($owner)->subject, 'Warning: The account shop uses 95% of its disk space'));

        // still there: no new mail; worse: one more
        $this->agent['disks'][0]['free_bytes'] = 3_000_000_000;
        $this->artisan('mycpanel:check-health')->assertSuccessful();
        Notification::assertSentToTimes($admin, AlertNotification::class, 4);
        Notification::assertSentTo($admin, AlertNotification::class, fn ($n) => $n->event === 'escalated' && $n->alert->key === 'disk:/');

        // a day later the open ones are repeated
        $this->travel(25)->hours();
        $this->artisan('mycpanel:check-health')->assertSuccessful();
        Notification::assertSentTo($admin, AlertNotification::class, fn ($n) => $n->event === 'reminder');

        // fixed
        $this->agent['disks'][0]['free_bytes'] = 60_000_000_000;
        $this->agent['services'][0]['active'] = 'active';
        $this->agent['accounts'][0]['usage']['disk_bytes'] = 0;
        $this->artisan('mycpanel:check-health')->assertSuccessful();
        $this->assertSame(0, Alert::open()->count());
        Notification::assertSentTo($owner, AlertNotification::class, fn ($n) => $n->event === 'resolved' && str_contains($n->toMail($owner)->subject, 'Resolved'));
    }

    public function test_the_agent_is_reported_after_two_misses_and_the_webhook_is_signed(): void
    {
        config(['mycpanel.alerts.webhook_url' => 'https://hooks.example.test/x', 'mycpanel.alerts.webhook_secret' => 's3cret']);
        User::factory()->admin()->create();
        $this->agent['up'] = false;
        $this->artisan('mycpanel:check-health')->assertFailed();
        $this->assertSame(0, Alert::count());
        $this->artisan('mycpanel:check-health')->assertFailed();
        $this->assertSame('critical', Alert::open()->where('key', 'agent')->value('severity'));
        Http::assertSent(function (Request $r) {
            return $r->url() === 'https://hooks.example.test/x' && $r['event'] === 'alert.raised' && $r['alert']['key'] === 'agent'
                && $r->header('X-Mycpanel-Signature')[0] === 'sha256='.hash_hmac('sha256', $r->body(), 's3cret');
        });
        $this->agent['up'] = true;
        $this->artisan('mycpanel:check-health')->assertSuccessful();
        $this->assertNotNull(Alert::where('key', 'agent')->value('resolved_at'));
        Http::assertSent(fn (Request $r) => str_starts_with($r->url(), 'https://hooks.example.test') && $r['event'] === 'alert.resolved');
    }

    public function test_a_failed_backup_alerts_the_owner_and_the_next_success_resolves_it(): void
    {
        $owner = User::factory()->create();
        $site = Domain::create(['domain' => 'shop.com', 'owner_id' => $owner->id, 'system_user' => 'shop']);
        $run = BackupRun::create(['domain_id' => $site->id, 'kind' => 'backup', 'destination' => 's3']);
        (new RunBackup($run->id, 7))->failed(new AgentException('S3: access denied', 400));
        $alert = Alert::open()->where('key', 'backup:shop.com')->sole();
        $this->assertStringContainsString('S3: access denied', $alert->message);
        Notification::assertSentTo($owner, AlertNotification::class);

        app(Alerts::class)->resolve('backup:shop.com');
        $this->assertSame(0, Alert::open()->count());
    }

    public function test_admin_page_lists_alerts_and_warns_without_a_mailer(): void
    {
        config(['mail.default' => 'log']);
        $admin = User::factory()->admin()->create();
        Alert::create(['key' => 'disk:/', 'kind' => 'disk', 'severity' => 'critical', 'title' => 'The filesystem holding / is 97% full', 'message' => 'x',
            'first_seen_at' => now(), 'last_seen_at' => now()]);
        $this->actingAs($admin)->get(route('admin.alerts'))->assertOk()->assertSee('97% full')->assertSee('are not e-mailed');
        Livewire::actingAs($admin)->test('pages::admin.alerts')->call('checkNow')->assertSee('Nothing needs attention')->assertSee('Resolved lately');
        $this->assertSame(0, Alert::open()->count());
        $this->actingAs(User::factory()->create())->get(route('admin.alerts'))->assertForbidden();
    }
}
