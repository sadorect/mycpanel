<?php

namespace Tests\Feature\Admin;

use App\Enums\DomainStatus;
use App\Jobs\UpdateAliases;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Queue;
use Livewire\Livewire;
use Tests\TestCase;

class AliasesTest extends TestCase
{
    use RefreshDatabase;

    private function site(string $domain = 'shop.com', array $attrs = [], ?User $owner = null): Domain
    {
        $d = Domain::create(['domain' => $domain, 'owner_id' => ($owner ?? User::factory()->create())->id, 'system_user' => 'shop']);
        $d->forceFill($attrs + ['status' => DomainStatus::Active])->save();

        return $d;
    }

    public function test_aliases_are_previewed_then_queued(): void
    {
        Queue::fake();
        Http::fake(['agent/v1/php' => Http::response(['versions' => []]), 'agent/v1/domains/aliases' => Http::response([
            'status' => 'planned', 'steps' => ['rewrite nginx config /etc/nginx/sites-available/shop.com.conf'], 'notes' => ['point each alias (and its www.) at this server in DNS']])]);
        $admin = User::factory()->admin()->create();
        $d = $this->site();

        Livewire::actingAs($admin)->test('pages::admin.domains')->call('editAliases', $d->id)->call('applyAliases')->assertStatus(422);
        Livewire::actingAs($admin)->test('pages::admin.domains')->call('editAliases', $d->id)
            ->set('aliasesText', "Shop.NET.\nwww.shop.org, shop.net")
            ->call('previewAliases')->assertHasNoErrors()->assertSee('rewrite nginx config')->assertSee('point each alias')
            ->call('applyAliases');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/domains/aliases') && $r['dry_run'] === true && $r['aliases'] === ['shop.net', 'shop.org']);
        $this->assertSame(DomainStatus::Updating, $d->fresh()->status);
        Queue::assertPushed(UpdateAliases::class, fn ($j) => $j->aliases === ['shop.net', 'shop.org'] && $j->actorId === $admin->id);
        $this->assertTrue(AuditLog::where('event', 'domain.aliases_requested')->exists());
    }

    public function test_names_served_elsewhere_are_refused(): void
    {
        Http::fake(['agent/v1/php' => Http::response(['versions' => []])]);
        $admin = User::factory()->admin()->create();
        $d = $this->site();
        $this->site('other.com', ['aliases' => ['taken.net']]);

        foreach (['other.com' => 'a site of its own', 'taken.net' => 'already an alias of other.com', 'shop.com' => "the site's own name", '10.0.0.1' => 'not a valid domain'] as $name => $msg) {
            Livewire::actingAs($admin)->test('pages::admin.domains')->call('editAliases', $d->id)
                ->set('aliasesText', $name)->call('previewAliases')->assertHasErrors('aliasesText')->assertSee($msg);
        }
        Http::assertNotSent(fn (Request $r) => str_contains($r->url(), 'aliases'));

        // a new site cannot take a name another site serves as an alias
        Livewire::actingAs($admin)->test('pages::admin.domains')->set('domain', 'taken.net')->set('ownerId', (string) $admin->id)
            ->set('systemUser', 'taken')->call('previewCreate')->assertHasErrors('domain');
    }

    public function test_job_records_the_aliases_and_the_certificate_names(): void
    {
        Http::fake(['agent/v1/domains/aliases' => Http::response(['status' => 'updated', 'notes' => []]),
            'agent/v1/domains' => Http::response([['domain' => 'shop.com', 'aliases' => ['shop.net'],
                'cert' => ['names' => ['shop.com', 'www.shop.com', 'shop.net', 'www.shop.net'], 'not_after' => now()->addDays(89)->toIso8601String()]]])]);
        $d = $this->site('shop.com', ['status' => DomainStatus::Updating, 'https' => true, 'cert_names' => ['shop.com', 'www.shop.com']]);

        UpdateAliases::dispatchSync($d->id, ['shop.net']);

        $d->refresh();
        $this->assertSame([['shop.net'], DomainStatus::Active], [$d->aliases, $d->status]);
        $this->assertTrue($d->certCovers('shop.net'));
        $this->assertSame(1, AuditLog::where('event', 'domain.aliases_changed')->count());
    }

    public function test_a_refused_change_leaves_the_site_as_it_was(): void
    {
        Http::fake(['agent/v1/domains/aliases' => Http::response(['error' => 'shop.net is already served by other.com'], 409)]);
        $d = $this->site('shop.com', ['status' => DomainStatus::Updating, 'aliases' => ['old.net']]);

        UpdateAliases::dispatchSync($d->id, ['shop.net']);

        $d->refresh();
        $this->assertSame([['old.net'], DomainStatus::Active], [$d->aliases, $d->status]);
        $this->assertStringContainsString('already served by other.com', $d->last_error);
        $this->assertTrue(AuditLog::where('event', 'domain.aliases_failed')->exists());
    }

    public function test_the_table_flags_aliases_the_certificate_lacks(): void
    {
        Http::fake(['agent/v1/php' => Http::response(['versions' => []])]);
        $this->site('shop.com', ['aliases' => ['shop.net', 'shop.org'], 'https' => true, 'cert_names' => ['shop.com', 'shop.net']]);

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.domains')
            ->assertSeeInOrder(['+ shop.net', '+ shop.org', 'no HTTPS']);
    }

    public function test_owners_see_their_aliases_and_can_host_their_zones(): void
    {
        Http::fake(['agent/v1/dns' => Http::response(['settings' => ['nameservers' => [['host' => 'ns1.host.net']]], 'configured' => true, 'zones' => [], 'types' => ['A']]),
            'agent/v1/dns/zones' => Http::response(['status' => 'planned', 'steps' => ['write the zone shop.net'], 'notes' => []]),
            'agent/v1/dns/zone*' => Http::response(['error' => 'no zone'], 404),
            'agent/*' => Http::response([])]);
        $owner = User::factory()->create();
        $this->site('shop.com', ['aliases' => ['shop.net']], $owner);
        $this->site('other.com', ['aliases' => ['other.net']]);

        $this->actingAs($owner)->get('/sites')->assertSee('Also served as: shop.net');
        Livewire::actingAs($owner)->test('pages::dns')->assertSee('shop.net')->assertDontSee('other.net')
            ->set('domain', 'shop.net')->call('ask', 'create')->assertSee('write the zone shop.net');
        Livewire::actingAs($owner)->test('pages::dns')->set('domain', 'other.net')->assertForbidden();
    }
}
