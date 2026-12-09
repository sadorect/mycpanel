<?php

namespace Tests\Feature\Auth;

use Illuminate\Foundation\Testing\RefreshDatabase;
use Laravel\Fortify\Features;
use Tests\TestCase;

class RegistrationTest extends TestCase
{
    use RefreshDatabase;

    protected function setUp(): void
    {
        parent::setUp();

        $this->skipUnlessFortifyHas(Features::registration());
    }

    public function test_registration_screen_can_be_rendered(): void
    {
        $response = $this->get(route('register'));

        $response->assertOk();
    }

    public function test_new_users_can_register(): void
    {
        $response = $this->post(route('register.store'), [
            'name' => 'John Doe',
            'username' => 'John.Doe',
            'email' => 'test@example.com',
            'password' => 'password',
            'password_confirmation' => 'password',
        ]);

        $response->assertSessionHasNoErrors()
            ->assertRedirect(route('dashboard', absolute: false));

        $this->assertAuthenticated();

        $user = \App\Models\User::where('email', 'test@example.com')->firstOrFail();
        $this->assertSame('john.doe', $user->username, 'usernames are stored lowercase');
        $this->assertSame(\App\Enums\Role::User, $user->role, 'self-registration never grants admin');
        $this->assertTrue($user->is_active);
        $this->assertNull($user->email_verified_at, 'email verification is the activation step');
    }

    public function test_registration_cannot_set_role_or_active_flag(): void
    {
        $this->post(route('register.store'), [
            'name' => 'Eve', 'username' => 'eve', 'email' => 'eve@example.com',
            'password' => 'password', 'password_confirmation' => 'password',
            'role' => 'admin', 'is_active' => 0,
        ])->assertSessionHasNoErrors();

        $user = \App\Models\User::where('email', 'eve@example.com')->firstOrFail();
        $this->assertSame(\App\Enums\Role::User, $user->role);
        $this->assertTrue($user->is_active);
    }

    public function test_username_must_be_unique_and_well_formed(): void
    {
        \App\Models\User::factory()->create(['username' => 'taken']);

        foreach (['TAKEN', 'a', 'has space', 'bad/char'] as $bad) {
            $this->post(route('register.store'), [
                'name' => 'X', 'username' => $bad, 'email' => 'x'.md5($bad).'@example.com',
                'password' => 'password', 'password_confirmation' => 'password',
            ])->assertSessionHasErrors('username');
        }
        $this->assertGuest();
    }
}
