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

/** Step 18: mail for a site's aliases. */
class MailAliasDomainsTest extends TestCase
{
    use RefreshDatabase;

    private function aliasView(array $extra = []): array
    {
        return $extra + ['domain' => 'shop.com', 'user' => 'shop', 'hostname' => 'mail.host.net', 'server_host' => 'mail.host.net', 'size_limit_mb' => 25,
            'zone_hosted' => false, 'records' => [], 'aliases' => [], 'mailboxes' => [], 'site_aliases' => ['shop.net'], 'alias_mail' => false];
    }

    private function owner(): User
    {
        $owner = User::factory()->create();
        $d = Domain::create(['domain' => 'shop.com', 'owner_id' => $owner->id, 'system_user' => 'shop']);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $owner;
    }

    public function test_owner_turns_on_mail_for_the_aliases(): void
    {
        $owner = $this->owner();
        Http::fake([
            'agent/v1/mail/alias-domains' => Http::response(['status' => 'updated', 'steps' => [], 'notes' => ['publish an MX record for shop.net pointing to mail.host.net where its DNS is hosted']]),
            'agent/v1/mail/domain?*' => Http::response($this->aliasView()),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true]]),
        ]);

        Livewire::actingAs($owner)->test('pages::mail')
            ->assertSee('Mail for the site\'s aliases')->assertSee('info@shop.net arrives in info@shop.com')
            ->call('setAliasMail', true)->assertHasNoErrors();

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/mail/alias-domains') && $r['domain'] === 'shop.com' && $r['enabled'] === true);
        $log = AuditLog::where('event', 'mail.alias_domains_changed')->sole();
        $this->assertTrue($log->metadata['enabled']);
    }

    public function test_receiving_aliases_list_their_records_and_can_be_turned_off(): void
    {
        $owner = $this->owner();
        Http::fake([
            'agent/v1/mail/alias-domains' => Http::response(['status' => 'updated', 'steps' => []]),
            'agent/v1/mail/domain?*' => Http::response($this->aliasView(['alias_mail' => true, 'alias_zones' => [['domain' => 'shop.net', 'zone_hosted' => true,
                'records' => [['name' => '@', 'type' => 'MX', 'priority' => 10, 'value' => 'mail.host.net'], ['name' => '@', 'type' => 'TXT', 'value' => 'v=spf1 mx ~all']]]]])),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true]]),
        ]);

        Livewire::actingAs($owner)->test('pages::mail')
            ->assertSee('MX 10 mail.host.net')->assertSee('(published here)')
            ->call('setAliasMail', false);

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/mail/alias-domains') && $r['enabled'] === false);
    }

    public function test_sites_without_aliases_do_not_offer_it_and_others_cannot_change_it(): void
    {
        $owner = $this->owner();
        Http::fake([
            'agent/v1/mail/domain?*' => Http::response($this->aliasView(['site_aliases' => []])),
            'agent/v1/mail' => Http::response(['setup' => ['enabled' => true]]),
        ]);
        Livewire::actingAs($owner)->test('pages::mail')->assertDontSee('Mail for the site\'s aliases');

        Livewire::actingAs(User::factory()->create())->test('pages::mail')->call('setAliasMail', true)->assertForbidden();
        Http::assertNotSent(fn (Request $r) => str_ends_with($r->url(), '/mail/alias-domains'));
    }
}
