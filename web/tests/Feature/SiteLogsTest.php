<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Models\Domain;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Tests\TestCase;

/** A site's visitor statistics and logs, for its owner. */
class SiteLogsTest extends TestCase
{
    use RefreshDatabase;

    private function site(User $owner, string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => $owner->id, 'system_user' => $user]);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function day(string $date, int $visitors): array
    {
        return ['date' => $date, 'requests' => $visitors * 5, 'visitors' => $visitors, 'pages' => $visitors * 2, 'bots' => 3, 'bytes' => 2048, 'status' => ['2xx' => $visitors * 5]];
    }

    private function fakeAgent(): void
    {
        Http::fake([
            'agent/v1/sites/stats*' => Http::response([
                'domain' => 'shop.com', 'from' => '2026-12-05', 'to' => '2026-12-11',
                'days' => [$this->day('2026-12-10', 12), $this->day('2026-12-11', 7)],
                'totals' => ['requests' => 95, 'visitors' => 19, 'pages' => 38, 'bots' => 6, 'bytes' => 4096],
                'top_pages' => [['key' => '/pricing', 'n' => 21]], 'referrers' => [['key' => 'news.example.org', 'n' => 4]], 'not_found' => [],
                'status' => ['2xx' => 90, '4xx' => 4, '5xx' => 1],
            ]),
            'agent/v1/sites/logs*' => Http::response(['domain' => 'shop.com', 'file' => 'error', 'size' => 40, 'lines' => ['PHP Fatal error: boom'], 'partial' => false]),
        ]);
    }

    public function test_owner_sees_statistics_and_logs_of_own_sites(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $this->site(User::factory()->create(), 'other');
        $this->fakeAgent();

        $this->actingAs($owner)->get(route('site-logs'))->assertOk()
            ->assertSee('Logs &amp; statistics', false)->assertSee('shop.com')->assertDontSee('other.com')
            ->assertSee('/pricing')->assertSee('news.example.org')->assertSee('No missing pages.');

        Livewire::actingAs($owner)->test('pages::site-logs')
            ->set('days', 7)
            ->set('tab', 'logs')->set('file', 'error')->set('grep', 'fatal')->call('search')
            ->assertSee('PHP Fatal error: boom');

        Http::assertSent(fn (Request $r) => str_contains($r->url(), '/v1/sites/stats') && $r['domain'] === 'shop.com' && (int) $r['days'] === 7);
        Http::assertSent(fn (Request $r) => str_contains($r->url(), '/v1/sites/logs') && $r['file'] === 'error' && $r['grep'] === 'fatal');
    }

    public function test_others_sites_and_unknown_logs_are_refused(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $this->site(User::factory()->create(), 'other');
        $this->fakeAgent();

        // a site of someone else in the address: the first own site is shown
        Livewire::actingAs($owner)->withQueryParams(['site' => 'other.com'])->test('pages::site-logs')->assertSet('site', 'shop.com');
        // set afterwards: refused
        Livewire::actingAs($owner)->test('pages::site-logs')->set('site', 'other.com')->assertForbidden();
        // a file outside the list falls back to the access log
        Livewire::actingAs($owner)->test('pages::site-logs')->set('tab', 'logs')->set('file', '../../etc/shadow')->assertSet('file', 'access');
        Http::assertNotSent(fn (Request $r) => $r['domain'] === 'other.com' || ($r['file'] ?? '') === '../../etc/shadow');
    }

    public function test_admin_sees_every_site(): void
    {
        $admin = User::factory()->admin()->create();
        $this->site(User::factory()->create());
        $this->site(User::factory()->create(), 'other');
        $this->fakeAgent();

        Livewire::actingAs($admin)->test('pages::site-logs')->set('site', 'other.com')->assertOk();
        Http::assertSent(fn (Request $r) => $r['domain'] === 'other.com');
    }
}
