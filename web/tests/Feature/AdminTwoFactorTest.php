<?php

namespace Tests\Feature;

use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Tests\TestCase;

class AdminTwoFactorTest extends TestCase
{
    use RefreshDatabase;

    public function test_admins_without_two_factor_are_sent_to_set_it_up(): void
    {
        $admin = User::factory()->admin()->withoutTwoFactor()->create();
        $this->actingAs($admin)->get(route('admin.domains'))->assertRedirect(route('security.edit'));
        $this->actingAs($admin)->get(route('dashboard'))->assertRedirect(route('security.edit'));
        $this->actingAs($admin)->withSession(['auth.password_confirmed_at' => time()])->get(route('security.edit'))->assertOk()->assertSee('Administrators must protect their account');
        $this->actingAs($admin)->get(route('profile.edit'))->assertOk();

        // site owners are not affected
        $this->actingAs(User::factory()->create())->get(route('dashboard'))->assertOk();

        // two-factor set up: through
        $admin->forceFill(['two_factor_secret' => encrypt('secret'), 'two_factor_confirmed_at' => now()])->save();
        $this->actingAs($admin)->get(route('admin.audit'))->assertOk();
    }

    public function test_it_can_be_turned_off(): void
    {
        config(['mycpanel.security.require_admin_2fa' => false]);
        $this->actingAs(User::factory()->admin()->withoutTwoFactor()->create())->get(route('admin.audit'))->assertOk();
    }

    public function test_failed_logins_are_written_for_fail2ban(): void
    {
        $log = storage_path('framework/testing/auth-failures.log');
        @unlink($log);
        config(['mycpanel.security.failed_login_log' => $log, 'mycpanel.captcha.enabled' => false]);
        User::factory()->create(['email' => 'a@example.test']);
        $this->post('/login', ['email' => 'a@example.test', 'password' => 'wrong'], ['REMOTE_ADDR' => '203.0.113.9']);
        $this->assertMatchesRegularExpression('/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d[+-]\d\d:\d\d mycpanel login failed from 203\.0\.113\.9\n$/', file_get_contents($log));
        @unlink($log);
    }
}
