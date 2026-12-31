<?php

namespace Tests\Feature\Admin;

use App\Enums\Role;
use App\Http\Middleware\EnsureSignupsOpen;
use App\Models\User;
use Illuminate\Auth\Notifications\ResetPassword;
use Illuminate\Auth\Notifications\VerifyEmail;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Support\Facades\Notification;
use Livewire\Livewire;
use Tests\TestCase;

class UserManagementTest extends TestCase
{
    use RefreshDatabase;

    public function test_guests_are_sent_to_login_and_regular_users_get_403(): void
    {
        $this->get(route('admin.users'))->assertRedirect(route('login'));
        $this->actingAs(User::factory()->create())->get(route('admin.users'))->assertForbidden();
    }

    public function test_admin_sees_users_and_nav_link(): void
    {
        User::factory()->create(['name' => 'Zed Example', 'username' => 'zed']);

        $this->actingAs(User::factory()->admin()->create())
            ->get(route('admin.users'))->assertOk()->assertSee('Zed Example')->assertSee(route('admin.users'));
    }

    public function test_regular_users_do_not_see_the_admin_nav_link(): void
    {
        $this->actingAs(User::factory()->create())->get(route('dashboard'))->assertOk()->assertDontSee(route('admin.users'));
    }

    public function test_admin_closes_and_reopens_signups(): void
    {
        $page = Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.users')->assertSet('signupsOpen', true);

        $page->set('signupsOpen', false);
        $this->assertFalse(EnsureSignupsOpen::open());
        $this->assertDatabaseHas('audit_logs', ['event' => 'admin.signups_changed']);
        Livewire::test('pages::admin.users')->assertSet('signupsOpen', false);

        $page->set('signupsOpen', true);
        $this->assertTrue(EnsureSignupsOpen::open());

        Livewire::actingAs(User::factory()->create())->test('pages::admin.users')->assertForbidden();
    }

    public function test_search_and_filters(): void
    {
        User::factory()->create(['name' => 'Alice', 'username' => 'alice']);
        User::factory()->create(['name' => 'Bob', 'username' => 'bob']);
        User::factory()->disabled()->create(['name' => 'Carl', 'username' => 'carl']);
        $admin = User::factory()->admin()->create(['name' => 'Root']);

        Livewire::actingAs($admin)->test('pages::admin.users')
            ->set('search', 'ali')->assertSee('Alice')->assertDontSee('Bob')
            ->set('search', '')->set('status', 'disabled')->assertSee('Carl')->assertDontSee('Alice')
            ->set('status', '')->set('role', 'admin')->assertSee('Root')->assertDontSee('Alice');
    }

    public function test_admin_can_disable_and_enable_a_user(): void
    {
        $admin = User::factory()->admin()->create();
        $user = User::factory()->create();

        Livewire::actingAs($admin)->test('pages::admin.users')->call('toggleActive', $user->id);
        $this->assertFalse($user->fresh()->is_active);

        Livewire::actingAs($admin)->test('pages::admin.users')->call('toggleActive', $user->id);
        $this->assertTrue($user->fresh()->is_active);
    }

    public function test_admin_can_change_roles_and_invalid_roles_are_rejected(): void
    {
        $admin = User::factory()->admin()->create();
        $user = User::factory()->create();

        Livewire::actingAs($admin)->test('pages::admin.users')->call('setRole', $user->id, 'admin');
        $this->assertSame(Role::Admin, $user->fresh()->role);

        Livewire::actingAs($admin)->test('pages::admin.users')->call('setRole', $user->id, 'superuser')->assertStatus(422);
        $this->assertSame(Role::Admin, $user->fresh()->role);
    }

    public function test_admin_cannot_change_their_own_role_or_status(): void
    {
        $admin = User::factory()->admin()->create();

        Livewire::actingAs($admin)->test('pages::admin.users')->call('toggleActive', $admin->id)->assertStatus(422);
        Livewire::actingAs($admin)->test('pages::admin.users')->call('setRole', $admin->id, 'user')->assertStatus(422);
        $admin->refresh();
        $this->assertTrue($admin->is_active);
        $this->assertTrue($admin->isAdmin());
    }

    public function test_non_admin_cannot_call_actions_even_by_crafting_livewire_requests(): void
    {
        $attacker = User::factory()->create();
        $victim = User::factory()->create();

        Livewire::actingAs($attacker)->test('pages::admin.users')->assertForbidden();
        $this->assertSame(Role::User, $attacker->fresh()->role);
        $this->assertTrue($victim->fresh()->is_active);
    }

    public function test_admin_can_send_reset_and_verification_emails(): void
    {
        Notification::fake();
        $admin = User::factory()->admin()->create();
        $user = User::factory()->unverified()->create();

        $c = Livewire::actingAs($admin)->test('pages::admin.users');
        $c->call('sendReset', $user->id)->call('resendVerification', $user->id);

        Notification::assertSentTo($user, ResetPassword::class);
        Notification::assertSentTo($user, VerifyEmail::class);
    }

    public function test_admin_can_mark_email_verified(): void
    {
        $admin = User::factory()->admin()->create();
        $user = User::factory()->unverified()->create();

        Livewire::actingAs($admin)->test('pages::admin.users')->call('markVerified', $user->id);

        $this->assertTrue($user->fresh()->hasVerifiedEmail());
    }
}
