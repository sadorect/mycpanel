<?php

namespace Tests\Feature\Admin;

use App\Enums\Role;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Support\Facades\Artisan;
use Illuminate\Support\Facades\DB;
use Tests\TestCase;

class MakeAdminCommandTest extends TestCase
{
    use RefreshDatabase;

    public function test_promotes_an_existing_user_and_activates_them(): void
    {
        $user = User::factory()->unverified()->disabled()->create(['email' => 'u@example.com']);

        $this->artisan('mycpanel:make-admin', ['email' => 'U@Example.com'])->assertSuccessful();

        $user->refresh();
        $this->assertSame(Role::Admin, $user->role);
        $this->assertTrue($user->is_active);
        $this->assertTrue($user->hasVerifiedEmail());
    }

    public function test_setup_link_creates_an_admin_without_a_known_password(): void
    {
        config(['app.url' => 'https://panel.example.com:8443']);
        $this->assertSame(0, Artisan::call('mycpanel:make-admin', ['email' => 'Boss@Example.com', '--setup-link' => true]));
        $out = Artisan::output();
        $this->assertStringContainsString('Created admin boss@example.com.', $out);
        $this->assertMatchesRegularExpression('#https://panel\.example\.com:8443/reset-password/[0-9a-f]{64}\?email=boss%40example\.com#', $out);
        $user = User::where('email', 'boss@example.com')->firstOrFail();
        $this->assertTrue($user->isAdmin());
        $this->assertSame(1, DB::table('password_reset_tokens')->where('email', 'boss@example.com')->count());

        // run again: a new link for the same admin
        $this->artisan('mycpanel:make-admin', ['email' => 'boss@example.com', '--setup-link' => true])
            ->expectsOutputToContain('/reset-password/')->assertSuccessful();
    }
}
