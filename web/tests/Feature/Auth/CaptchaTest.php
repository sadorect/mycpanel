<?php

namespace Tests\Feature\Auth;

use App\Models\User;
use App\Support\MathCaptcha;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Tests\TestCase;

class CaptchaTest extends TestCase
{
    use RefreshDatabase;

    protected function setUp(): void
    {
        parent::setUp();
        config(['mycpanel.captcha.enabled' => true]);
    }

    private function solve(): string
    {
        $q = MathCaptcha::challenge();           // "3 + 4"
        [$a, $b] = array_map('intval', explode('+', $q));

        return (string) ($a + $b);
    }

    public function test_login_form_shows_the_challenge(): void
    {
        $this->get(route('login'))->assertOk()->assertSee('Security check');
    }

    public function test_login_without_captcha_is_rejected_even_with_valid_credentials(): void
    {
        $user = User::factory()->create();

        $this->post(route('login.store'), ['email' => $user->email, 'password' => 'password'])
            ->assertSessionHasErrors('captcha');
        $this->assertGuest();
    }

    public function test_login_with_wrong_answer_is_rejected(): void
    {
        $user = User::factory()->create();
        $this->solve();

        $this->post(route('login.store'), ['email' => $user->email, 'password' => 'password', 'captcha' => '99'])
            ->assertSessionHasErrors('captcha');
        $this->assertGuest();
    }

    public function test_login_with_correct_answer_succeeds_and_answer_is_single_use(): void
    {
        $user = User::factory()->create();

        $this->post(route('login.store'), ['email' => $user->email, 'password' => 'password', 'captcha' => $this->solve()])
            ->assertSessionHasNoErrors();
        $this->assertAuthenticated();

        $this->post(route('logout'));
        // replaying the same answer without a new challenge must fail
        $this->post(route('login.store'), ['email' => $user->email, 'password' => 'password', 'captcha' => '2'])
            ->assertSessionHasErrors('captcha');
    }

    public function test_register_forgot_and_reset_require_the_captcha_too(): void
    {
        $this->post(route('register.store'), [
            'name' => 'A', 'username' => 'abc', 'email' => 'a@example.com', 'password' => 'password', 'password_confirmation' => 'password',
        ])->assertSessionHasErrors('captcha');
        $this->assertDatabaseMissing('users', ['email' => 'a@example.com']);

        $this->post(route('password.email'), ['email' => 'a@example.com'])->assertSessionHasErrors('captcha');
        $this->post(route('password.update'), ['token' => 't', 'email' => 'a@example.com', 'password' => 'x', 'password_confirmation' => 'x'])
            ->assertSessionHasErrors('captcha');
    }

    public function test_non_numeric_or_array_answers_fail_safely(): void
    {
        $this->solve();
        $this->post(route('login.store'), ['email' => 'a@b.c', 'password' => 'x', 'captcha' => ['7']])->assertSessionHasErrors('captcha');
        $this->solve();
        $this->post(route('login.store'), ['email' => 'a@b.c', 'password' => 'x', 'captcha' => '7abc'])->assertSessionHasErrors('captcha');
    }
}
