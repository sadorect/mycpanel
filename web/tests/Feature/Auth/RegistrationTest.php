<?php

namespace Tests\Feature\Auth;

use App\Enums\Role;
use App\Http\Middleware\EnsureSignupsOpen;
use App\Models\PanelSetting;
use App\Models\User;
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

        $user = User::where('email', 'test@example.com')->firstOrFail();
        $this->assertSame('john.doe', $user->username, 'usernames are stored lowercase');
        $this->assertSame(Role::User, $user->role, 'self-registration never grants admin');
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

        $user = User::where('email', 'eve@example.com')->firstOrFail();
        $this->assertSame(Role::User, $user->role);
        $this->assertTrue($user->is_active);
    }

    public function test_closed_signups_block_the_page_the_form_and_the_username_check(): void
    {
        $this->get(route('login'))->assertSee(route('register'));
        PanelSetting::put(EnsureSignupsOpen::SETTING, true);

        $this->get(route('login'))->assertOk()->assertDontSee(route('register'));
        $this->get(route('register'))->assertRedirect(route('login'))->assertSessionHas('status');
        $this->post(route('register.store'), [
            'name' => 'Eve', 'username' => 'eve', 'email' => 'eve@example.com',
            'password' => 'password', 'password_confirmation' => 'password',
        ])->assertForbidden();
        $this->getJson(route('username.available', ['username' => 'eve']))->assertForbidden();
        $this->assertGuest();
        $this->assertSame(0, User::count());

        // existing accounts still sign in
        $user = User::factory()->create();
        $this->post(route('login.store'), ['email' => $user->email, 'password' => 'password'])->assertSessionHasNoErrors();
        $this->assertAuthenticatedAs($user);
    }

    public function test_username_must_be_unique_and_well_formed(): void
    {
        User::factory()->create(['username' => 'taken']);

        foreach (['TAKEN', 'a', 'has space', 'bad/char'] as $bad) {
            $this->post(route('register.store'), [
                'name' => 'X', 'username' => $bad, 'email' => 'x'.md5($bad).'@example.com',
                'password' => 'password', 'password_confirmation' => 'password',
            ])->assertSessionHasErrors('username');
        }
        $this->assertGuest();
    }
}
