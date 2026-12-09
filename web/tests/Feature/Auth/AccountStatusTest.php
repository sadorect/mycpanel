<?php

namespace Tests\Feature\Auth;

use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Tests\TestCase;

class AccountStatusTest extends TestCase
{
    use RefreshDatabase;

    public function test_disabled_user_cannot_log_in_and_is_told_why(): void
    {
        $user = User::factory()->disabled()->create();

        $this->post(route('login.store'), ['email' => $user->email, 'password' => 'password'])
            ->assertSessionHasErrors(['email' => 'This account has been disabled. Contact an administrator.']);
        $this->assertGuest();
    }

    public function test_wrong_password_does_not_reveal_that_an_account_is_disabled(): void
    {
        $user = User::factory()->disabled()->create();

        $this->post(route('login.store'), ['email' => $user->email, 'password' => 'wrong'])
            ->assertSessionHasErrors('email');
        $this->assertStringNotContainsString('disabled', session('errors')->first('email'));
    }

    public function test_user_disabled_mid_session_is_logged_out_on_next_request(): void
    {
        $user = User::factory()->create();
        $this->actingAs($user)->get(route('dashboard'))->assertOk();

        $user->forceFill(['is_active' => false])->save();

        $this->get(route('dashboard'))->assertRedirect(route('login'));
        $this->assertGuest();
    }

    public function test_unverified_user_must_verify_email_before_using_the_panel(): void
    {
        $user = User::factory()->unverified()->create();

        $this->actingAs($user)->get(route('dashboard'))->assertRedirect(route('verification.notice'));
    }
}
