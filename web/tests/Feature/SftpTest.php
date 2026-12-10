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

class SftpTest extends TestCase
{
    use RefreshDatabase;

    private const KEY = 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMatggJxpz6hlFRtthqSBaap9H6jJQ35JbWgqO3pJETB me@laptop';

    private function site(?User $owner = null, string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => ($owner ?? User::factory()->create())->id, 'system_user' => $user]);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function list(bool $enabled = true, array $keys = []): array
    {
        return ['passwords_allowed' => true, 'accounts' => [
            ['user' => 'shop', 'enabled' => $enabled, 'password_set' => false, 'keys' => $keys],
            ['user' => 'other', 'enabled' => true, 'password_set' => true, 'keys' => []],
        ]];
    }

    public function test_admin_enables_after_a_preview(): void
    {
        Http::fake(['agent/v1/sftp' => Http::response($this->list(false)),
            'agent/v1/sftp/enable' => Http::response(['status' => 'planned', 'steps' => ['add shop to mycpanel-sftp (SFTP login allowed)'], 'notes' => []])]);
        $this->site();
        $admin = User::factory()->admin()->create();

        Livewire::actingAs($admin)->test('pages::admin.sftp')->assertSee('shop.com')
            ->call('confirm', 'shop', true)->assertSee('add shop to mycpanel-sftp')->call('apply');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/sftp/enable') && $r['dry_run'] === true);
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/sftp/enable') && $r['dry_run'] === false && $r['user'] === 'shop');
        $this->assertSame(1, AuditLog::where('event', 'sftp.enabled')->count());
    }

    public function test_admin_page_is_admin_only_and_rejects_unknown_accounts(): void
    {
        Http::fake(['agent/v1/sftp' => Http::response($this->list())]);
        $this->actingAs(User::factory()->create())->get(route('admin.sftp'))->assertForbidden();
        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.sftp')->call('confirm', 'root', true)->assertStatus(404);
    }

    public function test_owner_sees_connection_details_and_manages_keys(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        Http::fake(['agent/v1/sftp' => Http::response($this->list(true, [['type' => 'ssh-ed25519', 'fingerprint' => 'SHA256:abc', 'comment' => 'me@laptop']])),
            'agent/v1/sftp/keys' => Http::response(['status' => 'keys_set', 'keys' => [['fingerprint' => 'SHA256:abc']]])]);

        Livewire::actingAs($owner)->test('pages::sites')
            ->assertSee('sftp -P 22 shop@')->assertSee('SHA256:abc')->assertDontSee('other@')
            ->set('newKey.shop', self::KEY)->call('addKey', 'shop')->assertHasNoErrors()
            ->call('removeKey', 'shop', 'SHA256:abc');

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/sftp/keys') && $r['add'] === [self::KEY]);
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/sftp/keys') && $r['remove'] === ['SHA256:abc']);
        $this->assertSame(1, AuditLog::where('event', 'sftp.key_added')->count());
    }

    public function test_agent_rejection_of_a_key_is_shown(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        Http::fake(['agent/v1/sftp' => Http::response($this->list()),
            'agent/v1/sftp/keys' => Http::response(['error' => 'key 1: RSA keys need at least 2048 bits (this one has 1024)'], 400)]);
        Livewire::actingAs($owner)->test('pages::sites')->set('newKey.shop', 'ssh-rsa AAAA')->call('addKey', 'shop')
            ->assertHasErrors('newKey.shop')->assertSee('2048 bits');
    }

    public function test_owners_cannot_touch_other_accounts(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $this->site(null, 'other');
        Http::fake(['agent/v1/sftp' => Http::response($this->list())]);
        Livewire::actingAs($owner)->test('pages::sites')->call('removeKey', 'other', 'SHA256:x')->assertForbidden();
        Livewire::actingAs($owner)->test('pages::sites')->call('resetSftpPassword', 'other')->assertForbidden();
        Http::assertNotSent(fn (Request $r) => str_contains($r->url(), '/sftp/keys') || str_contains($r->url(), '/sftp/password'));
    }

    public function test_password_reset_requires_confirmation_and_is_shown_once(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        Http::fake(['agent/v1/sftp' => Http::response($this->list()), 'agent/v1/sftp/password' => Http::response(['status' => 'password_set', 'password' => 'Xy7pQ2mN9vR4tL8kW3sD6fH1'])]);

        Livewire::actingAs($owner)->test('pages::sites')->call('resetSftpPassword', 'shop')->assertRedirect(route('password.confirm'));
        Http::assertNotSent(fn (Request $r) => str_contains($r->url(), '/sftp/password'));

        session()->put('auth.password_confirmed_at', time());
        Livewire::actingAs($owner)->test('pages::sites')->call('resetSftpPassword', 'shop')->assertSee('Xy7pQ2mN9vR4tL8kW3sD6fH1')
            ->call('forgetSftpPassword')->assertSet('sftpRevealed', null);
        $entry = AuditLog::where('event', 'sftp.password_reset')->sole();
        $this->assertStringNotContainsString('Xy7p', json_encode($entry->metadata));
    }

    public function test_sites_page_works_when_sftp_is_off_on_the_agent(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        Http::fake(['agent/v1/sftp' => Http::response(['error' => 'not enabled'], 503)]);
        $this->actingAs($owner)->get(route('sites'))->assertOk()->assertDontSee('SFTP (file upload)');
    }
}
