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

/** Step 17: spam filtering, Sieve filters and vacation answers. */
class MailHygieneTest extends TestCase
{
    use RefreshDatabase;

    private function site(User $owner, string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => $owner->id, 'system_user' => $user]);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function mailView(array $box = []): array
    {
        return ['domain' => 'shop.com', 'user' => 'shop', 'hostname' => 'mail.host.net', 'server_host' => 'mail.host.net', 'size_limit_mb' => 25,
            'zone_hosted' => false, 'records' => [], 'aliases' => [],
            'mailboxes' => [$box + ['local' => 'info', 'address' => 'info@shop.com', 'quota_mb' => 0, 'used_bytes' => 0]]];
    }

    public function test_admin_turns_on_spam_filtering(): void
    {
        Http::fake([
            'agent/v1/mail/setup' => Http::response(['status' => 'planned', 'steps' => ['write rspamd settings /etc/rspamd/local.d/actions.conf']]),
            'agent/v1/dns' => Http::response(['error' => 'off'], 503),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true, 'hostname' => 'mail.host.net', 'size_limit_mb' => 25], 'domains' => [], 'spam_available' => true, 'sieve_available' => true]),
        ]);

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.mail-dns')
            ->assertSet('spamEnabled', false)->assertSee('Filter spam')
            ->set('spamEnabled', true)->set('junkScore', 8)->set('rejectScore', 7)
            ->call('ask', 'setup')->assertHasErrors('rejectScore')
            ->set('rejectScore', 16)->set('greylisting', false)
            ->call('ask', 'setup')->assertSee('actions.conf')->call('apply');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/mail/setup') && $r['dry_run'] === false
            && $r['spam'] === ['enabled' => true, 'greylisting' => false, 'junk_score' => 8.0, 'reject_score' => 16.0]);
        $this->assertTrue(AuditLog::where('event', 'mail.setup')->first()->metadata['spam']['enabled']);
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/mail/setup') && $r['srs'] === false);
    }

    public function test_sender_rewriting_is_on_by_default_where_postsrsd_is_installed(): void
    {
        Http::fake([
            'agent/v1/mail/setup' => Http::response(['status' => 'planned', 'steps' => ['start sender rewriting (mycpanel-postsrsd)']]),
            'agent/v1/dns' => Http::response(['error' => 'off'], 503),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => false], 'domains' => [], 'srs_available' => true]),
        ]);

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.mail-dns')
            ->assertSet('srs', true)->assertSee('Rewrite the sender of forwarded mail')
            ->set('mailHostname', 'mail.host.net')->call('ask', 'setup')->assertSee('mycpanel-postsrsd')->call('apply');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/mail/setup') && $r['dry_run'] === false && $r['srs'] === true);
    }

    public function test_sender_rewriting_keeps_its_setting_and_says_what_is_missing(): void
    {
        Http::fake([
            'agent/v1/dns' => Http::response(['error' => 'off'], 503),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true, 'srs' => false], 'domains' => [], 'srs_available' => false]),
        ]);

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.mail-dns')
            ->assertSet('srs', false)->assertSee('Install postsrsd');
    }

    public function test_spam_filtering_says_why_it_is_unavailable(): void
    {
        Http::fake([
            'agent/v1/dns' => Http::response(['error' => 'off'], 503),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true, 'spam' => ['enabled' => false]], 'domains' => [],
                'spam_available' => false, 'spam_problem' => 'rspamd is not installed (package rspamd)', 'sieve_available' => false]),
        ]);

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.mail-dns')
            ->assertSee('rspamd is not installed (package rspamd)')->assertDontSee('Filter spam')->assertSee('dovecot-sieve');
    }

    public function test_owner_sets_filters_and_a_vacation_answer(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        Http::fake([
            'agent/v1/mail/filters' => Http::response(['status' => 'updated']),
            'agent/v1/mail/domain?*' => Http::response($this->mailView(['filters' => [['field' => 'from', 'match' => 'is', 'value' => 'boss@corp.com', 'action' => 'copy', 'target' => 'me@phone.net']]])),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true], 'sieve_available' => true]),
        ]);

        $c = Livewire::actingAs($owner)->test('pages::mail')->assertSee('1 filter')
            ->call('editFilters', 'info')->assertCount('filters', 1)->assertSet('filters.0.target', 'me@phone.net')
            ->call('addFilter')->set('filters.1.value', 'Invoice')->set('filters.1.target', '')
            ->call('saveFilters')->assertHasErrors('filters.1.target');
        $c->set('filters.1.target', 'Bills')
            ->call('addFilter')->set('filters.2.field', 'header')->set('filters.2.header', 'List-Id')->set('filters.2.value', 'noise')->set('filters.2.action', 'discard')
            ->set('vacationOn', true)->set('vacationBody', 'Back on Monday.')->set('vacationStart', '2026-12-20')->set('vacationEnd', '2026-12-01')
            ->call('saveFilters')->assertHasErrors('vacationEnd')
            ->set('vacationEnd', '2027-01-05')->set('vacationDays', 3)
            ->call('saveFilters')->assertHasNoErrors();

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/mail/filters') && $r['local'] === 'info'
            && $r['filters'] === [
                ['field' => 'from', 'match' => 'is', 'value' => 'boss@corp.com', 'action' => 'copy', 'target' => 'me@phone.net'],
                ['field' => 'subject', 'match' => 'contains', 'value' => 'Invoice', 'action' => 'move', 'target' => 'Bills'],
                ['field' => 'header', 'header' => 'List-Id', 'match' => 'contains', 'value' => 'noise', 'action' => 'discard'],
            ]
            && $r['vacation'] === ['enabled' => true, 'subject' => 'Out of office', 'body' => 'Back on Monday.', 'start' => '2026-12-20', 'end' => '2027-01-05', 'days' => 3]);
        $log = AuditLog::where('event', 'mail.filters_changed')->sole();
        $this->assertSame(['domain' => 'shop.com', 'address' => 'info@shop.com', 'filters' => 3, 'vacation' => true], $log->metadata);
    }

    public function test_turning_everything_off_sends_no_vacation_and_agent_errors_show(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        Http::fake([
            'agent/v1/mail/filters' => Http::sequence()->push(['error' => 'the generated Sieve script does not compile'], 422)->push(['status' => 'updated']),
            'agent/v1/mail/domain?*' => Http::response($this->mailView(['vacation' => ['enabled' => true, 'subject' => 'Away', 'body' => 'x', 'days' => 1]])),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true], 'sieve_available' => true]),
        ]);

        Livewire::actingAs($owner)->test('pages::mail')->assertSee('vacation answer')
            ->call('editFilters', 'info')->assertSet('vacationOn', true)->set('vacationOn', false)
            ->call('saveFilters')->assertSee('does not compile')
            ->call('saveFilters')->assertHasNoErrors();

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/mail/filters') && $r['filters'] === [] && $r['vacation'] === null);
    }

    public function test_filters_need_sieve_and_stay_with_the_owner(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $other = User::factory()->create();
        $this->site($other, 'mine');
        Http::fake([
            'agent/v1/mail/domain?*' => Http::response($this->mailView()),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true], 'sieve_available' => false]),
        ]);

        Livewire::actingAs($owner)->test('pages::mail')->assertDontSeeHtml('editFilters(');
        Livewire::actingAs($other)->test('pages::mail')->set('domain', 'shop.com')->assertForbidden();
        Http::assertNotSent(fn (Request $r) => str_ends_with($r->url(), '/mail/filters'));
    }

    public function test_admin_sets_sending_limits_and_sees_what_accounts_sent(): void
    {
        Http::fake([
            'agent/v1/mail/limits' => Http::response(['status' => 'planned', 'steps' => ["write rspamd's sending limits /etc/rspamd/rspamd.local.lua"]]),
            'agent/v1/mail/sending' => Http::response(['accounts' => [
                ['user' => 'blog', 'limit' => 200, 'own' => false, 'sent' => 12],
                ['user' => 'shop', 'limit' => 50, 'own' => true, 'sent' => 50],
                ['user' => 'spam', 'limit' => 0, 'own' => true, 'sent' => 0],
            ]]),
            'agent/v1/dns' => Http::response(['error' => 'off'], 503),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true, 'hostname' => 'mail.host.net', 'spam' => ['enabled' => true],
                'limits' => ['default_per_hour' => 200, 'accounts' => ['shop' => 50, 'spam' => 0]]], 'domains' => [], 'spam_available' => true]),
        ]);

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.mail-dns')
            ->assertSet('defaultPerHour', 200)->assertSet('accountLimits', ['shop' => '50', 'spam' => '0'])
            ->assertSee('Sending limits')->assertSee('limit reached')->assertSee('may not send')
            ->set('accountLimits.blog', '-3')->call('ask', 'limits')->assertHasErrors('accountLimits.blog')
            ->set('accountLimits.blog', '20')->set('accountLimits.shop', '')
            ->call('ask', 'limits')->assertSee('rspamd.local.lua')->call('apply');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/mail/limits') && $r['dry_run'] === false
            && $r['default_per_hour'] === 200 && (array) $r['accounts'] === ['blog' => 20, 'spam' => 0]);
        $this->assertSame(['default_per_hour' => 200, 'accounts' => ['blog' => 20, 'spam' => 0], 'status' => 'planned'], AuditLog::where('event', 'mail.limits_changed')->sole()->metadata);
    }

    public function test_limits_need_spam_filtering_and_host_records_are_listed(): void
    {
        Http::fake([
            'agent/v1/dns' => Http::response(['error' => 'off'], 503),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true, 'hostname' => 'mail.host.net', 'spam' => ['enabled' => false]], 'domains' => [],
                'host_records' => [['name' => 'mail.host.net', 'type' => 'TXT', 'value' => 'v=spf1 a mx ~all'], ['name' => 'mc202612._domainkey.mail.host.net', 'type' => 'TXT', 'value' => 'v=DKIM1; k=rsa; p=MIIB']]]),
        ]);

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.mail-dns')
            ->assertDontSee('Sending limits')->assertSee('mc202612._domainkey.mail.host.net')->assertSee('Publish these records');
        Http::assertNotSent(fn (Request $r) => str_contains($r->url(), '/mail/sending'));
    }

    public function test_admin_turns_on_webmail_and_owners_get_the_link(): void
    {
        Http::fake([
            'agent/v1/mail/setup' => Http::response(['status' => 'planned', 'steps' => ["write webmail's site on port 2096"], 'notes' => ['webmail will be at https://mail.host.net:2096/: open port 2096 in the firewall']]),
            'agent/v1/dns' => Http::response(['error' => 'off'], 503),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true, 'hostname' => 'mail.host.net', 'webmail' => ['enabled' => false]], 'domains' => [], 'webmail_available' => true]),
        ]);

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.mail-dns')
            ->assertSee('Offer webmail')->set('webmail', true)->set('webmailPort', 80)
            ->call('ask', 'setup')->assertHasErrors('webmailPort')
            ->set('webmailPort', 2096)->call('ask', 'setup')->assertSee('open port 2096')->call('apply');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/mail/setup') && $r['dry_run'] === false && $r['webmail'] === ['enabled' => true, 'port' => 2096]);

        $owner = User::factory()->create();
        $this->site($owner);
        Http::fake([
            'agent/v1/mail/domain?*' => Http::response($this->mailView() + ['webmail_url' => 'https://mail.host.net:2096/']),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true], 'sieve_available' => true]),
        ]);
        Livewire::actingAs($owner)->test('pages::mail')->assertSeeHtml('href="https://mail.host.net:2096/"');
    }

    public function test_webmail_says_what_is_missing(): void
    {
        Http::fake([
            'agent/v1/dns' => Http::response(['error' => 'off'], 503),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true], 'domains' => [], 'webmail_available' => false,
                'webmail_problem' => 'Roundcube is not installed (packages roundcube-core and roundcube-sqlite3)']),
        ]);

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.mail-dns')
            ->assertSee('roundcube-sqlite3')->assertDontSee('Offer webmail');
    }
}
