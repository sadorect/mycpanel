<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Jobs\InstallWordPress;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\User;
use App\Models\WordPressInstall;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Queue;
use Livewire\Livewire;
use Tests\TestCase;

/** API tokens and the REST API. */
class ApiTest extends TestCase
{
    use RefreshDatabase;

    private function site(User $owner, string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => $owner->id, 'system_user' => $user, 'php_version' => '8.4']);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function token(User $u, array $abilities = ['read']): string
    {
        return $u->createToken('test', $abilities)->plainTextToken;
    }

    public function test_tokens_are_created_shown_once_and_revoked(): void
    {
        $u = User::factory()->create();
        $this->actingAs($u)->get(route('api-tokens.edit'))->assertRedirect(); // password confirmation first

        $page = Livewire::actingAs($u)->test('pages::settings.api-tokens')
            ->set('name', 'deploy')->set('access', 'write')->set('expires', '30')->call('create');
        $plain = $page->get('plain');
        $this->assertMatchesRegularExpression('/^\d+\|mycp_\w{40}/', $plain);
        $t = $u->tokens()->sole();
        $this->assertSame(['read', 'write'], $t->abilities);
        $this->assertTrue($t->expires_at->between(now()->addDays(29), now()->addDays(31)));
        $page->call('forget')->assertSet('plain', null);

        $this->withToken($plain)->getJson('/api/v1/me')->assertOk()->assertJsonPath('token.name', 'deploy');
        $page->call('revoke', $t->id);
        $this->app['auth']->forgetGuards();
        $this->withToken($plain)->getJson('/api/v1/me')->assertUnauthorized();
        $this->assertSame(['api.token_created', 'api.token_revoked'], AuditLog::whereLike('event', 'api.%')->orderBy('id')->pluck('event')->all());
    }

    public function test_no_session_and_no_bad_token_reaches_the_api(): void
    {
        $u = User::factory()->create();
        $this->actingAs($u)->getJson('/api/v1/me')->assertUnauthorized();
        $this->app['auth']->forgetGuards();
        $this->withToken('mycp_nonsense')->getJson('/api/v1/sites')->assertUnauthorized();

        $expired = $u->createToken('old', ['read'], now()->subDay())->plainTextToken;
        $this->withToken($expired)->getJson('/api/v1/me')->assertUnauthorized();
    }

    public function test_a_disabled_account_is_refused(): void
    {
        $u = User::factory()->create();
        $plain = $this->token($u);
        $u->forceFill(['is_active' => false])->save();
        $this->withToken($plain)->getJson('/api/v1/me')->assertForbidden();
    }

    public function test_sites_are_only_the_owners(): void
    {
        $u = User::factory()->admin()->create();
        $this->site($u);
        $this->site(User::factory()->create(), 'other');
        $plain = $this->token($u);
        $this->withToken($plain)->getJson('/api/v1/sites')->assertOk()->assertJsonCount(1, 'sites')->assertJsonPath('sites.0.domain', 'shop.com');
        $this->withToken($plain)->getJson('/api/v1/sites/shop.com')->assertOk()->assertJsonPath('php', '8.4');
        // even an admin's token cannot see another account's site
        $this->withToken($plain)->getJson('/api/v1/sites/other.com')->assertNotFound();
        $this->withToken($plain)->getJson('/api/v1/sites/other.com/logs?file=access')->assertNotFound();
    }

    public function test_read_tokens_cannot_change_anything(): void
    {
        Http::fake();
        $u = User::factory()->create();
        $this->site($u);
        $plain = $this->token($u);
        $this->withToken($plain)->postJson('/api/v1/sites/shop.com/mailboxes', ['local' => 'info'])->assertForbidden();
        $this->withToken($plain)->deleteJson('/api/v1/sites/shop.com/mailboxes/info')->assertForbidden();
        $this->withToken($plain)->postJson('/api/v1/sites/shop.com/wordpress', ['title' => 'x', 'admin' => 'a', 'email' => 'a@b.test'])->assertForbidden();
        Http::assertNothingSent();
    }

    public function test_mailboxes_and_logs_via_the_agent(): void
    {
        Http::fake([
            'agent/v1/mail/mailboxes/delete' => Http::response(['status' => 'deleted', 'steps' => []]),
            'agent/v1/mail/mailboxes' => Http::response(['status' => 'created', 'password' => 'Secr3t-once', 'steps' => []]),
            'agent/v1/mail/domain?*' => Http::response(['mailboxes' => [['address' => 'info@shop.com', 'quota_mb' => 500, 'used_bytes' => 10, 'internal' => 'x']]]),
            'agent/v1/sites/logs?*' => Http::response(['lines' => ['GET / 200']]),
        ]);
        $u = User::factory()->create();
        $this->site($u);
        $plain = $this->token($u, ['read', 'write']);

        $this->withToken($plain)->getJson('/api/v1/sites/shop.com/mailboxes')->assertOk()
            ->assertExactJson(['mailboxes' => [['address' => 'info@shop.com', 'quota_mb' => 500, 'used_bytes' => 10]]]);
        $this->withToken($plain)->postJson('/api/v1/sites/shop.com/mailboxes', ['local' => 'Bad Name'])->assertUnprocessable();
        $this->withToken($plain)->postJson('/api/v1/sites/shop.com/mailboxes', ['local' => 'sales', 'quota_mb' => 100])->assertCreated()
            ->assertJson(['address' => 'sales@shop.com', 'password' => 'Secr3t-once']);
        $this->withToken($plain)->deleteJson('/api/v1/sites/shop.com/mailboxes/sales')->assertNoContent();
        $this->withToken($plain)->getJson('/api/v1/sites/shop.com/logs?file=access&lines=5')->assertOk()->assertJsonPath('lines.0', 'GET / 200');
        $this->withToken($plain)->getJson('/api/v1/sites/shop.com/logs?file=../../etc/passwd')->assertUnprocessable();

        $created = AuditLog::where('event', 'mail.mailbox_created')->sole();
        $this->assertSame('api token "test"', $created->metadata['via']);
        $this->assertArrayNotHasKey('password', $created->metadata);
    }

    public function test_wordpress_install_and_password_shown_once(): void
    {
        Queue::fake();
        $u = User::factory()->create();
        $site = $this->site($u);
        $plain = $this->token($u, ['read', 'write']);

        $id = $this->withToken($plain)->postJson('/api/v1/sites/shop.com/wordpress', ['title' => 'Shop', 'admin' => 'boss', 'email' => 'boss@shop.test'])
            ->assertAccepted()->assertJsonPath('status', 'pending')->json('id');
        Queue::assertPushed(InstallWordPress::class);
        $this->withToken($plain)->postJson('/api/v1/sites/shop.com/wordpress', ['title' => 'Shop', 'admin' => 'boss', 'email' => 'boss@shop.test'])->assertConflict();

        WordPressInstall::find($id)->forceFill(['status' => 'done', 'password' => 'wp-pass', 'url' => 'https://shop.com/'])->save();
        $this->withToken($plain)->getJson("/api/v1/wordpress/$id")->assertOk()->assertJsonPath('admin_password', 'wp-pass');
        $this->withToken($plain)->getJson("/api/v1/wordpress/$id")->assertOk()->assertJsonMissingPath('admin_password');

        $other = $this->token(User::factory()->create());
        $this->app['auth']->forgetGuards();
        $this->withToken($other)->getJson("/api/v1/wordpress/$id")->assertNotFound();
        $this->assertSame($site->id, WordPressInstall::find($id)->domain_id);
    }
}
