<?php

namespace Tests\Feature\Admin;

use App\Enums\DomainStatus;
use App\Jobs\ConfigureHttps;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use App\Services\CertificateSync;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Queue;
use Livewire\Livewire;
use Tests\TestCase;

class HttpsTest extends TestCase
{
    use RefreshDatabase;

    private function site(array $attrs = []): Domain
    {
        $d = Domain::create(['domain' => 'shop.com', 'owner_id' => User::factory()->create()->id, 'system_user' => 'shop']);
        $d->forceFill($attrs + ['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function agentList(?string $notAfter, ?string $renewError = null): array
    {
        return [['domain' => 'shop.com', 'user' => 'shop', 'https' => ['names' => ['shop.com'], 'hsts' => false, 'renew_error' => $renewError],
            'cert' => $notAfter ? ['names' => ['shop.com'], 'issuer' => "Let's Encrypt R11", 'not_after' => $notAfter] : null]];
    }

    public function test_https_needs_a_preview_then_queues_the_job(): void
    {
        Queue::fake();
        Http::fake(['agent/v1/php' => Http::response(['versions' => []]), 'agent/v1/domains/https' => Http::response([
            'status' => 'planned', 'steps' => ['request a certificate for shop.com, www.shop.com (HTTP-01 challenge)'], 'notes' => []])]);
        $admin = User::factory()->admin()->create();
        $d = $this->site();

        $c = Livewire::actingAs($admin)->test('pages::admin.domains')->call('editHttps', $d->id);
        $c->call('applyHttps')->assertStatus(422);
        $c = Livewire::actingAs($admin)->test('pages::admin.domains')->call('editHttps', $d->id)->set('httpsHsts', true)
            ->call('previewHttps')->assertSee('request a certificate')->call('applyHttps');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/https') && $r['dry_run'] === true && $r['hsts'] === true && $r['www'] === true);
        $this->assertSame(DomainStatus::Updating, $d->fresh()->status);
        Queue::assertPushed(ConfigureHttps::class, fn ($j) => $j->enable && $j->hsts && $j->actorId === $admin->id);
    }

    public function test_job_success_records_https_and_the_expiry(): void
    {
        Http::fake(['agent/v1/domains/https' => Http::response(['status' => 'updated', 'notes' => []]),
            'agent/v1/domains' => Http::response($this->agentList(now()->addDays(89)->toIso8601String()))]);
        $d = $this->site(['status' => DomainStatus::Updating]);

        ConfigureHttps::dispatchSync($d->id, true, true);

        $d->refresh();
        $this->assertTrue($d->https && $d->hsts);
        $this->assertSame(DomainStatus::Active, $d->status);
        $this->assertSame(88, $d->certDaysLeft());
        $this->assertSame('green', $d->certColor());
        $this->assertSame(1, AuditLog::where('event', 'domain.https_enabled')->count());
    }

    public function test_ca_refusal_restores_the_site_without_retrying(): void
    {
        Http::fake(['agent/v1/domains/https' => Http::sequence()
            ->push(['error' => 'the change failed and was rolled back', 'detail' => 'step 3: the CA could not verify shop.com over HTTP'], 500)
            ->push(['error' => 'shop.com does not resolve in DNS yet'], 400)]);
        foreach (['could not verify', 'does not resolve'] as $expect) {
            $d = $this->site(['status' => DomainStatus::Updating]);
            ConfigureHttps::dispatchSync($d->id, true); // must not throw (no retry against the rate-limited CA)
            $d->refresh();
            $this->assertSame(DomainStatus::Active, $d->status);
            $this->assertFalse($d->https);
            $this->assertStringContainsString($expect, $d->last_error);
            $d->delete();
        }
    }

    public function test_agent_down_is_retried(): void
    {
        Http::fake(['agent/v1/domains/https' => Http::response(['error' => 'down'], 503)]);
        $d = $this->site(['status' => DomainStatus::Updating]);
        $this->expectException(AgentException::class);
        (new ConfigureHttps($d->id, true))->handle(app(AgentClient::class), app(CertificateSync::class));
    }

    public function test_sync_flags_failing_renewals_once_a_day(): void
    {
        Http::fake(['agent/v1/domains' => Http::response($this->agentList(now()->addDays(10)->toIso8601String(), 'acme: rate limited'))]);
        $d = $this->site(['https' => true]);

        $this->artisan('mycpanel:sync-certificates')->expectsOutputToContain('shop.com needs attention')->assertSuccessful();
        $this->artisan('mycpanel:sync-certificates')->assertSuccessful();

        $d->refresh();
        $this->assertSame('acme: rate limited', $d->cert_error);
        $this->assertSame('red', $d->certColor());
        $this->assertSame(1, AuditLog::where('event', 'certificate.attention')->count(), 'warned once per day');

        $this->actingAs($d->owner)->get(route('sites'))->assertSee('HTTPS · 9 days')->assertSee('Renewal failing: acme: rate limited');
    }

    public function test_badge_colours(): void
    {
        $d = $this->site(['https' => true, 'cert_expires_at' => now()->addDays(60)]);
        $this->assertSame('green', $d->certColor());
        $d->cert_expires_at = now()->addDays(12);
        $this->assertSame('amber', $d->certColor());
        $d->cert_expires_at = now()->addDays(3);
        $this->assertSame('red', $d->certColor());
        $d->https = false;
        $this->assertNull($d->certDaysLeft());
    }

    public function test_dns_validation_with_a_wildcard_is_queued_with_its_options(): void
    {
        Queue::fake();
        Http::fake(['agent/v1/php' => Http::response(['versions' => []]), 'agent/v1/domains/https' => Http::response([
            'status' => 'planned', 'steps' => ['request a certificate for shop.com, *.shop.com (DNS-01: a TXT record in the zone, removed afterwards)'], 'notes' => []])]);
        $admin = User::factory()->admin()->create();
        $d = $this->site();

        Livewire::actingAs($admin)->test('pages::admin.domains')->call('editHttps', $d->id)
            ->set('httpsMethod', 'dns-01')->assertSee('Wildcard')->set('httpsWildcard', true)
            ->call('previewHttps')->assertSee('DNS-01')->call('applyHttps');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/https') && $r['method'] === 'dns-01' && $r['wildcard'] === true && ! isset($r['key']));
        Queue::assertPushed(ConfigureHttps::class, fn ($j) => $j->method === 'dns-01' && $j->wildcard);
    }

    public function test_uploaded_certificates_are_installed_directly_and_the_key_is_kept_nowhere(): void
    {
        Queue::fake();
        $key = "-----BEGIN PRIVATE KEY-----\nSECRETKEYMATERIAL\n-----END PRIVATE KEY-----";
        Http::fake([
            'agent/v1/php' => Http::response(['versions' => []]),
            'agent/v1/domains/https' => Http::response(['status' => 'updated', 'steps' => ['install the uploaded certificate for shop.com (Example CA, expires 2027-12-01)'], 'notes' => ['the certificate does not cover mail.shop.com']]),
            'agent/v1/domains' => Http::response([['domain' => 'shop.com', 'https' => ['names' => ['shop.com'], 'method' => 'upload'],
                'cert' => ['names' => ['shop.com'], 'issuer' => 'Example CA', 'not_after' => now()->addDays(20)->toIso8601String()]]]),
        ]);
        $admin = User::factory()->admin()->create();
        $d = $this->site();

        $c = Livewire::actingAs($admin)->test('pages::admin.domains')->call('editHttps', $d->id)->set('httpsMethod', 'upload')
            ->call('previewHttps')->assertHasErrors(['httpsCert', 'httpsKey'])
            ->set('httpsCert', "-----BEGIN CERTIFICATE-----\nX\n-----END CERTIFICATE-----")->set('httpsKey', $key)
            ->call('previewHttps')->assertHasNoErrors()->assertSee('install the uploaded certificate')->assertSee('does not cover mail.shop.com')
            ->call('applyHttps')->assertSet('httpsKey', '');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/https') && $r['dry_run'] === false && $r['method'] === 'upload' && $r['key'] === $key);
        Queue::assertNothingPushed();
        $d->refresh();
        $this->assertTrue($d->https);
        $this->assertTrue($d->certUploaded());
        $this->assertSame('amber', $d->certColor()); // 20 days left, and nobody renews it
        $this->assertSame(1, AuditLog::where('event', 'domain.certificate_uploaded')->count());
        $this->assertSame(1, AuditLog::where('event', 'certificate.attention')->count());
        $this->assertStringNotContainsString('SECRETKEYMATERIAL', AuditLog::all()->toJson());
    }
}
