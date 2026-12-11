<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Jobs\CreateDomain;
use App\Jobs\DeleteDomain;
use App\Jobs\DeleteKeptAccount;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Models\KeptAccount;
use App\Models\User;
use App\Services\Agent\AgentClient;
use Illuminate\Database\QueryException;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Queue;
use Livewire\Livewire;
use Tests\TestCase;

/** An account is deleted only once nothing of it is left on the server. */
class AccountDeletionTest extends TestCase
{
    use RefreshDatabase;

    private function site(User $owner, string $domain = 'shop.com', string $user = 'shop', DomainStatus $status = DomainStatus::Active): Domain
    {
        $d = Domain::create(['domain' => $domain, 'owner_id' => $owner->id, 'system_user' => $user]);
        $d->forceFill(['status' => $status])->save();

        return $d;
    }

    private function tryDelete(User $u)
    {
        return Livewire::actingAs($u)->test('pages::settings.delete-user-modal')->set('password', 'password')->call('deleteUser');
    }

    public function test_sites_databases_and_kept_accounts_block_deletion(): void
    {
        $u = User::factory()->create();
        $site = $this->site($u);
        $db = HostedDatabase::create(['engine' => 'mysql', 'name' => 'shop_wp', 'owner_id' => $u->id, 'system_user' => 'shop']);

        $this->actingAs($u)->get(route('profile.edit'))->assertOk()->assertSee('1 site')->assertSee('1 database')
            ->assertDontSee('data-test="delete-user-button"', false);
        $this->tryDelete($u)->assertHasErrors('password');
        $this->assertModelExists($u);

        $site->delete();
        $db->delete();
        KeptAccount::create(['system_user' => 'shop', 'owner_id' => $u->id]);
        $this->tryDelete($u)->assertHasErrors('password');
        $this->assertModelExists($u);
    }

    public function test_deletion_clears_what_only_the_panel_keeps(): void
    {
        $u = User::factory()->create();
        $failed = $this->site($u, 'broken.com', 'brok', DomainStatus::Failed);
        $u->createToken('ci', ['read']);

        $this->actingAs($u)->get(route('profile.edit'))->assertOk()->assertSee('data-test="delete-user-button"', false);
        $this->tryDelete($u)->assertHasNoErrors()->assertRedirect('/');
        $this->assertModelMissing($u);
        $this->assertModelMissing($failed);
        $this->assertDatabaseCount('personal_access_tokens', 0);
        $this->assertTrue(AuditLog::where('event', 'user.deleted')->exists());
    }

    public function test_the_database_refuses_deleting_an_owner_of_a_kept_account(): void
    {
        $u = User::factory()->create();
        KeptAccount::create(['system_user' => 'shop', 'owner_id' => $u->id]);
        $this->expectException(QueryException::class);
        $u->delete();
    }

    public function test_deleting_the_last_site_without_its_account_keeps_the_account(): void
    {
        Http::fake([
            'agent/v1/domains/delete' => Http::response(['status' => 'deleted', 'notes' => ['system user "shop" has no site now; it is kept and can be deleted later']]),
            'agent/v1/accounts/kept' => Http::response(['accounts' => [['user' => 'shop', 'home' => '/home/shop', 'since' => '2026-12-11T00:00:00Z']]]),
        ]);
        $u = User::factory()->create();
        $one = $this->site($u, 'one.com', 'shop', DomainStatus::Deleting);
        $two = $this->site($u, 'two.com', 'shop');

        (new DeleteDomain($one->id))->handle(app(AgentClient::class));
        $this->assertDatabaseCount('kept_accounts', 0); // two.com still uses it

        $two->forceFill(['status' => DomainStatus::Deleting])->save();
        (new DeleteDomain($two->id))->handle(app(AgentClient::class));
        $this->assertSame($u->id, KeptAccount::where('system_user', 'shop')->sole()->owner_id);

        // removing the account too: nothing is kept
        $three = $this->site(User::factory()->create(), 'three.com', 'other', DomainStatus::Deleting);
        (new DeleteDomain($three->id, true))->handle(app(AgentClient::class));
        $this->assertNull(KeptAccount::where('system_user', 'other')->first());
    }

    public function test_admins_delete_kept_accounts(): void
    {
        Queue::fake();
        $admin = User::factory()->admin()->create(['two_factor_secret' => encrypt('x'), 'two_factor_confirmed_at' => now()]);
        $owner = User::factory()->create();
        $kept = KeptAccount::create(['system_user' => 'shop', 'owner_id' => $owner->id]);

        $page = Livewire::actingAs($admin)->test('pages::admin.domains')->assertSee('System accounts without sites')->assertSee('shop')
            ->call('confirmDeleteKept', $kept->id)->set('keptConfirm', 'wrong')->call('deleteKept')->assertHasErrors('keptConfirm');
        $page->set('keptConfirm', 'shop')->call('deleteKept')->assertHasNoErrors();
        Queue::assertPushed(DeleteKeptAccount::class);
        $this->assertSame('deleting', $kept->fresh()->status);

        Http::fake(['agent/v1/accounts/delete' => Http::response(['status' => 'deleted', 'steps' => []])]);
        (new DeleteKeptAccount($kept->id, $admin->id))->handle(app(AgentClient::class));
        Http::assertSent(fn (Request $r) => $r->url() === 'http://agent/v1/accounts/delete' && $r['user'] === 'shop');
        $this->assertModelMissing($kept);
        $this->assertTrue(AuditLog::where('event', 'account.deleted')->exists());
    }

    public function test_a_refused_kept_account_deletion_is_shown(): void
    {
        Http::fake(['agent/v1/accounts/delete' => Http::response(['error' => 'system user "shop" still has database shop_db; remove that first'], 409)]);
        $kept = KeptAccount::create(['system_user' => 'shop', 'owner_id' => User::factory()->create()->id]);
        $kept->forceFill(['status' => 'deleting'])->save();
        (new DeleteKeptAccount($kept->id))->handle(app(AgentClient::class));
        $this->assertSame('kept', $kept->fresh()->status);
        $this->assertStringContainsString('shop_db', $kept->fresh()->last_error);
    }

    public function test_a_kept_account_cannot_go_to_another_owner_and_is_released_by_a_new_site(): void
    {
        $admin = User::factory()->admin()->create(['two_factor_secret' => encrypt('x'), 'two_factor_confirmed_at' => now()]);
        $owner = User::factory()->create();
        $other = User::factory()->create();
        KeptAccount::create(['system_user' => 'shop', 'owner_id' => $owner->id]);

        Livewire::actingAs($admin)->test('pages::admin.domains')
            ->set('domain', 'new.com')->set('ownerId', $other->id)->set('systemUser', 'shop')->call('previewCreate')
            ->assertHasErrors('systemUser');

        Http::fake(['agent/v1/domains' => Http::response(['status' => 'created', 'notes' => []])]);
        $d = $this->site($owner, 'again.com', 'shop', DomainStatus::Pending);
        (new CreateDomain($d->id))->handle(app(AgentClient::class));
        $this->assertDatabaseCount('kept_accounts', 0);
    }
}
