<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\User;
use App\Support\ResourceUsage;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Tests\TestCase;

class LimitsTest extends TestCase
{
    use RefreshDatabase;

    private function site(User $owner, string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => $owner->id, 'system_user' => $user]);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function report(bool $quota = false): array
    {
        $usage = ['disk_bytes' => 900 * 1024 * 1024, 'files' => 10, 'disk_source' => $quota ? 'quota' : 'scan', 'disk_measured' => now()->subMinutes(5)->toIso8601String(),
            'memory_bytes' => 300 * 1024 * 1024, 'cpu_usec' => 1000, 'tasks' => 7];

        return ['defaults' => ['cpu_percent' => 0, 'memory_mb' => 512, 'tasks' => 0, 'disk_mb' => 0], 'quota' => $quota,
            'quota_note' => $quota ? null : 'user quotas are off on /home: add usrquota',
            'accounts' => [
                ['user' => 'shop', 'custom' => true, 'limits' => ['cpu_percent' => 100, 'memory_mb' => 1024, 'tasks' => 100, 'disk_mb' => 1000], 'usage' => $usage],
                ['user' => 'other', 'custom' => false, 'limits' => ['cpu_percent' => 0, 'memory_mb' => 512, 'tasks' => 0, 'disk_mb' => 0], 'usage' => $usage],
            ]];
    }

    public function test_admin_sets_an_accounts_limits_after_a_preview(): void
    {
        Http::fake(['agent/v1/limits*' => function (Request $r) {
            if ($r->method() === 'GET') {
                return Http::response($this->report());
            }

            return Http::response(['status' => $r['dry_run'] ? 'planned' : 'updated', 'steps' => ['write mycpanel-shop.slice (CPU 150%)'], 'notes' => ['disk limit NOT enforced']]);
        }]);
        $this->site(User::factory()->create());
        $admin = User::factory()->admin()->create();

        Livewire::actingAs($admin)->test('pages::admin.limits')
            ->assertSee('shop.com')->assertSee('add usrquota')->assertSee('own limits')
            ->call('edit', 'shop')->assertSet('custom', true)->assertSet('form.memory_mb', 1024)
            ->set('form.cpu_percent', 150)
            ->call('review')->assertSee('write mycpanel-shop.slice')->assertSee('NOT enforced')
            ->call('apply')->assertHasNoErrors();

        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && str_ends_with($r->url(), '/v1/limits') && $r['dry_run'] === true && $r['limits']['cpu_percent'] === 150);
        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && str_ends_with($r->url(), '/v1/limits') && $r['dry_run'] === false && $r['user'] === 'shop' && $r['custom'] === true);
        $log = AuditLog::where('event', 'limits.set')->sole();
        $this->assertSame(150, $log->metadata['limits']['cpu_percent']);
    }

    public function test_defaults_and_validation(): void
    {
        Http::fake(['agent/v1/limits*' => fn (Request $r) => $r->method() === 'GET' ? Http::response($this->report()) : Http::response(['status' => 'planned', 'steps' => ['save the default limits'], 'notes' => []])]);
        $admin = User::factory()->admin()->create();

        Livewire::actingAs($admin)->test('pages::admin.limits')
            ->call('edit', '')->assertSet('form.memory_mb', 512)
            ->set('form.memory_mb', 10)->call('review')->assertHasErrors('form.memory_mb')
            ->set('form.memory_mb', 2048)->call('review')->assertHasNoErrors()->assertSee('save the default limits')
            ->set('form.tasks', 50)->assertSet('preview', null) // a change needs a new preview
            ->call('review')->call('apply');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/limits/defaults') && $r['dry_run'] === false && $r['limits']['memory_mb'] === 2048 && $r['limits']['tasks'] === 50);
        $this->assertSame(1, AuditLog::where('event', 'limits.defaults')->count());
    }

    public function test_admin_only_and_unknown_accounts(): void
    {
        Http::fake(['agent/v1/limits*' => Http::response($this->report())]);
        $this->actingAs(User::factory()->create())->get(route('admin.limits'))->assertForbidden();
        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.limits')->call('edit', 'root')->assertStatus(404);
    }

    public function test_agent_without_limits_says_how_to_enable(): void
    {
        Http::fake(['agent/v1/limits*' => Http::response(['error' => 'not configured'], 503)]);
        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.limits')->assertSee('--limits');
    }

    public function test_owner_sees_only_their_accounts_usage(): void
    {
        Http::fake(['agent/v1/limits*' => Http::response($this->report()), 'agent/v1/sftp' => Http::response(['accounts' => []])]);
        $owner = User::factory()->create();
        $this->site($owner);

        Livewire::actingAs($owner)->test('pages::sites')
            ->assertSee('Resource usage')->assertSeeHtml('data-test="usage-shop"')->assertDontSeeHtml('data-test="usage-other"')
            ->assertSee('900 MB')->assertSee('1 GB')->assertSee('disk measured 5 minutes ago');
    }

    public function test_usage_rows_and_cpu_from_two_samples(): void
    {
        Cache::flush();
        $acct = $this->report()['accounts'][0];
        $rows = collect(ResourceUsage::rows($acct))->keyBy('key');
        $this->assertSame('—', $rows['cpu']['used']); // first sample
        $this->assertSame(90, $rows['disk']['percent']);
        $this->assertSame('red', $rows['disk']['color']);
        $this->assertSame(29, $rows['memory']['percent']);
        $this->assertSame('no limit', collect(ResourceUsage::rows($this->report()['accounts'][1]))->keyBy('key')['cpu']['limit']);

        Cache::put('limits.cpu.shop', ['usec' => 0, 'at' => microtime(true) - 10], 60);
        $this->assertSame(50, ResourceUsage::cpuPercent('shop', 5_000_000)); // 5 s of CPU in 10 s
    }
}
