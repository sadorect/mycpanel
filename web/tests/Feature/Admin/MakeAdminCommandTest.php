<?php

namespace Tests\Feature\Admin;

use App\Enums\Role;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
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
}
