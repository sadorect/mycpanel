<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Tests\TestCase;

/** Step 13: DNS zones, mail domains and mailboxes, server-wide settings. */
class MailDnsTest extends TestCase
{
    use RefreshDatabase;

    private function site(User $owner, string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => $owner->id, 'system_user' => $user]);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function zone(array $records = []): array
    {
        return ['domain' => 'shop.com', 'user' => 'shop', 'dnssec' => false, 'serial' => 2026121001, 'records' => $records,
            'managed' => [['name' => '@', 'type' => 'NS', 'value' => 'ns1.host.net', 'managed' => 'nameservers'], ['name' => '@', 'type' => 'MX', 'priority' => 10, 'value' => 'mail.host.net', 'managed' => 'mail']],
            'nameservers' => ['ns1.host.net', 'ns2.host.net']];
    }

    private function overview(): array
    {
        return ['settings' => ['nameservers' => [['host' => 'ns1.host.net'], ['host' => 'ns2.host.net']], 'ipv4' => '203.0.113.5'], 'configured' => true, 'zones' => [], 'types' => []];
    }

    public function test_pages_require_login_and_admin_settings_require_admin(): void
    {
        $this->get(route('dns'))->assertRedirect(route('login'));
        $this->get(route('mail'))->assertRedirect(route('login'));
        $this->actingAs(User::factory()->create())->get(route('admin.mail-dns'))->assertForbidden();
    }

    public function test_owner_creates_a_zone_and_edits_records(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $records = [['id' => 'r1', 'name' => 'www', 'type' => 'A', 'value' => '203.0.113.5']];
        Http::fake([
            'agent/v1/dns/zone?*' => Http::sequence()->push(['error' => 'not hosted'], 404)->push(['error' => 'not hosted'], 404)->whenEmpty(Http::response($this->zone($records))),
            'agent/v1/dns/zones' => Http::response(['status' => 'planned', 'steps' => ['write zone file for shop.com']]),
            'agent/v1/dns/records' => Http::response(['status' => 'updated']),
            'agent/v1/dns' => Http::response($this->overview()),
        ]);

        Livewire::actingAs($owner)->test('pages::dns')
            ->assertSee('ns1.host.net, ns2.host.net')
            ->call('ask', 'create')->assertSee('write zone file for shop.com')
            ->call('applyAction')
            ->assertSee('203.0.113.5')->assertSee('mail.host.net')
            ->call('edit', '')->set('rName', 'blog')->set('rType', 'CNAME')->set('rValue', 'shop.com')->call('saveRecord')->assertHasNoErrors()
            ->call('deleteRecord', 'r1');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/dns/zones') && $r['dry_run'] === true);
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/dns/records') && count($r['records']) === 2 && $r['records'][1]['name'] === 'blog');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/dns/records') && $r['records'] === []);
        $this->assertSame(['dns.zone_created', 'dns.record_added', 'dns.record_deleted'], AuditLog::where('event', 'like', 'dns.%')->orWhere('event', 'like', 'mail.%')->orderBy('id')->pluck('event')->all());
    }

    public function test_owners_cannot_reach_other_peoples_domains(): void
    {
        $this->site(User::factory()->create());
        $intruder = User::factory()->create();
        $this->site($intruder, 'mine');
        Http::fake(['agent/v1/dns/zone?*' => Http::response($this->zone()), 'agent/v1/dns' => Http::response($this->overview()),
            'agent/v1/mail/domain?*' => Http::response(['error' => 'x'], 404), 'agent/v1/mail' => Http::response(['setup' => ['enabled' => true]])]);

        Livewire::actingAs($intruder)->test('pages::dns')->assertSet('domain', 'mine.com')->set('domain', 'shop.com')->assertForbidden();
        Livewire::actingAs($intruder)->test('pages::mail')->set('domain', 'shop.com')->assertForbidden();
        Http::assertNotSent(fn (Request $r) => $r->method() === 'POST');
    }

    public function test_zone_deletion_needs_the_typed_name(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        Http::fake(['agent/v1/dns/zone?*' => Http::response($this->zone()), 'agent/v1/dns' => Http::response($this->overview()),
            'agent/v1/dns/zones/delete' => Http::response(['status' => 'planned', 'steps' => ['move zone files aside']])]);

        Livewire::actingAs($owner)->test('pages::dns')->call('ask', 'delete')->call('applyAction')->assertHasErrors('confirmName')
            ->set('confirmName', 'shop.com')->call('applyAction')->assertHasNoErrors();

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/zones/delete') && $r['dry_run'] === false);
    }

    public function test_mailboxes_show_the_password_once_and_resetting_needs_a_confirmed_password(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $view = ['domain' => 'shop.com', 'user' => 'shop', 'hostname' => 'mail.host.net', 'size_limit_mb' => 25, 'zone_hosted' => false,
            'mailboxes' => [['local' => 'info', 'address' => 'info@shop.com', 'quota_mb' => 100, 'used_bytes' => 52428800]],
            'aliases' => [['local' => '*', 'to' => ['info@shop.com']]],
            'records' => [['name' => '@', 'type' => 'MX', 'priority' => 10, 'value' => 'mail.host.net'], ['name' => 'mc202612._domainkey', 'type' => 'TXT', 'value' => 'v=DKIM1; k=rsa; p=AAA']]];
        Http::fake([
            'agent/v1/mail/domain?*' => Http::response($view),
            'agent/v1/mail/mailboxes' => Http::response(['status' => 'created', 'password' => 'Gen-Erated-Pass-123']),
            'agent/v1/mail/mailboxes/password' => Http::response(['status' => 'updated', 'password' => 'Second-Pass-456']),
            'agent/v1/mail/aliases' => Http::response(['status' => 'updated']),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true, 'hostname' => 'mail.host.net']]),
        ]);

        $c = Livewire::actingAs($owner)->test('pages::mail')
            ->assertSee('catch-all')->assertSee('v=DKIM1; k=rsa; p=AAA')->assertSee('50 MB')->assertSee('Publish these records')
            ->set('newLocal', 'Bad..Name')->call('createMailbox')->assertHasErrors('newLocal')
            ->set('newLocal', 'Sales')->call('createMailbox')->assertHasNoErrors()
            ->assertSee('Gen-Erated-Pass-123')->call('forgetPassword')->assertSet('revealed', null)
            ->call('resetPassword', 'info')->assertRedirect(route('password.confirm'));
        Http::assertNotSent(fn (Request $r) => str_ends_with($r->url(), '/mailboxes/password'));

        session(['auth.password_confirmed_at' => time()]);
        Livewire::actingAs($owner)->test('pages::mail')->call('resetPassword', 'info')->assertSee('Second-Pass-456')
            ->call('editAlias', '')->set('aliasLocal', 'team')->set('aliasTo', 'a@x.org, b@y.org')->call('saveAlias')->assertHasNoErrors();

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/mail/mailboxes') && $r['local'] === 'sales');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/mail/aliases') && $r['aliases'] === [['local' => '*', 'to' => ['info@shop.com']], ['local' => 'team', 'to' => ['a@x.org', 'b@y.org']]]);
        $this->assertSame(['mail.mailbox_created', 'mail.password_reset', 'mail.aliases_changed'], AuditLog::where('event', 'like', 'dns.%')->orWhere('event', 'like', 'mail.%')->orderBy('id')->pluck('event')->all());
        $this->assertStringNotContainsString('Pass', AuditLog::all()->toJson());
    }

    public function test_mailbox_deletion_needs_the_typed_address(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        Http::fake(['agent/v1/mail/domain?*' => Http::response(['hostname' => 'm', 'size_limit_mb' => 25, 'zone_hosted' => true, 'mailboxes' => [], 'aliases' => [], 'records' => []]),
            'agent/v1/mail/mailboxes/delete' => Http::response(['status' => 'deleted']), 'agent/v1/mail' => Http::response(['setup' => ['enabled' => true]])]);

        Livewire::actingAs($owner)->test('pages::mail')->call('askDelete', 'info')->set('confirmAddress', 'info')->call('deleteMailbox')->assertHasErrors('confirmAddress')
            ->set('confirmAddress', 'info@shop.com')->call('deleteMailbox')->assertHasNoErrors();
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/mailboxes/delete') && $r['local'] === 'info');
    }

    public function test_agent_without_mail_or_dns_says_how_to_enable_it(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        Http::fake(['agent/*' => Http::response(['error' => 'off'], 503)]);
        Livewire::actingAs($owner)->test('pages::mail')->assertSee('--mail');
        Livewire::actingAs($owner)->test('pages::dns')->assertSee('--dns');
        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.mail-dns')->assertSee('--mail')->assertSee('--dns');
    }

    public function test_admin_saves_dns_settings_and_sets_up_mail(): void
    {
        Http::fake([
            'agent/v1/dns/settings' => Http::response(['status' => 'planned', 'steps' => ['rewrite 0 zones']]),
            'agent/v1/mail/setup' => Http::response(['status' => 'planned', 'steps' => ['postconf -e myhostname=mail.host.net'], 'notes' => ['open ports 25, 465, 587, 993']]),
            'agent/v1/dns' => Http::response(['settings' => ['nameservers' => [], 'ttl' => 0], 'configured' => false]),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => false], 'domains' => []]),
        ]);

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.mail-dns')
            ->assertCount('nameservers', 2)
            ->set('nameservers.0.host', 'NS1.host.net')->set('nameservers.0.ipv4', '203.0.113.5')->set('nameservers.1.host', 'ns2.host.net')
            ->set('secondaries', '198.51.100.1, 198.51.100.2')->set('ipv4', '203.0.113.5')
            ->call('ask', 'dns')->assertSee('rewrite 0 zones')->call('apply')
            ->set('mailHostname', 'mail.host.net')->call('ask', 'setup')->assertSee('open ports 25')->call('apply');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/dns/settings') && $r['dry_run'] === false
            && $r['settings']['nameservers'] === [['host' => 'ns1.host.net', 'ipv4' => '203.0.113.5'], ['host' => 'ns2.host.net']]
            && $r['settings']['secondaries'] === ['198.51.100.1', '198.51.100.2']);
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/mail/setup') && $r['hostname'] === 'mail.host.net' && $r['size_limit_mb'] === 25);
        $this->assertSame(['dns.settings_changed', 'mail.setup'], AuditLog::where('event', 'like', 'dns.%')->orWhere('event', 'like', 'mail.%')->orderBy('id')->pluck('event')->all());
    }

    public function test_admin_adds_and_removes_dns_provider_accounts(): void
    {
        $accounts = [];
        Http::fake(function (Request $r) use (&$accounts) {
            $path = parse_url($r->url(), PHP_URL_PATH);

            return match (true) {
                $path === '/v1/dns/providers' => Http::response(['accounts' => $accounts]),
                $path === '/v1/dns/providers/add' && ($r->data()['token'] ?? '') === 'bad-token-xxxxxxxxxxxxxx' => Http::response(['error' => 'the provider refused these credentials: Cloudflare: Invalid access token (9109)'], 400),
                $path === '/v1/dns/providers/add' => tap(Http::response(['status' => 'added', 'account' => ['id' => 'abc123', 'kind' => $r['kind'], 'name' => $r['name']]]),
                    function () use (&$accounts, $r) {
                        $accounts[] = ['id' => 'abc123', 'kind' => $r['kind'], 'name' => $r['name'], 'access_key' => 'AKIA************', 'created_at' => '2026-12-11T00:00:00Z'];
                    }),
                $path === '/v1/dns/providers/remove' => tap(Http::response(['status' => 'removed']), function () use (&$accounts) {
                    $accounts = [];
                }),
                $path === '/v1/dns/route' && $r['domain'] === 'example.com' => Http::response(['domain' => 'example.com', 'ok' => true, 'via' => 'Route 53 account AWS']),
                $path === '/v1/dns/route' => Http::response(['domain' => $r['domain'], 'ok' => false, 'error' => 'no DNS provider account holds it: add a CNAME']),
                default => Http::response(['error' => 'not enabled'], 503),
            };
        });
        $admin = User::factory()->admin()->create();
        $page = Livewire::actingAs($admin)->test('pages::admin.mail-dns')->assertSee('Certificates for domains with DNS elsewhere')
            ->set('providerName', 'CF')->call('addProvider')->assertHasErrors('providerToken')
            ->set('providerToken', 'bad-token-xxxxxxxxxxxxxx')->call('addProvider')->assertHasErrors('providerName')->assertSee('Invalid access token')
            ->set('providerKind', 'route53')->set('providerName', 'AWS')->set('providerAccessKey', 'AKIATESTACCESSKEY1')->set('providerSecret', 'abcdefghijklmnopqrstuvwxyz0123456789ABCD')
            ->call('addProvider')->assertHasNoErrors()->assertSet('providerSecret', '')->assertSee('AWS')->assertSee('Route 53');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/providers/add') && $r['kind'] === 'route53' && $r['secret_key'] === 'abcdefghijklmnopqrstuvwxyz0123456789ABCD' && ! isset($r['token']));
        $log = AuditLog::where('event', 'dns.provider_added')->sole();
        $this->assertStringNotContainsString('abcdefghijklmnop', json_encode($log->metadata));

        $page->set('routeDomain', '*.example.com')->call('checkRoute')->assertSee('through Route 53 account AWS')
            ->set('routeDomain', 'other.org')->call('checkRoute')->assertSee('add a CNAME')
            ->call('removeProvider', 'abc123')->assertDontSee('AKIA****');
        $this->assertTrue(AuditLog::where('event', 'dns.provider_removed')->exists());
    }
}
