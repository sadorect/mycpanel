<?php

namespace Tests\Feature\Auth;

use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Tests\TestCase;

class UsernameAvailabilityTest extends TestCase
{
    use RefreshDatabase;

    public function test_reports_availability_case_insensitively(): void
    {
        User::factory()->create(['username' => 'taken']);

        $this->getJson(route('username.available', ['username' => 'Taken']))->assertOk()->assertJson(['available' => false]);
        $this->getJson(route('username.available', ['username' => 'fresh_name']))->assertOk()->assertJson(['available' => true]);
        $this->getJson(route('username.available', ['username' => 'a b']))->assertOk()->assertJson(['available' => false]);
    }

    public function test_is_throttled(): void
    {
        for ($i = 0; $i < 30; $i++) {
            $this->getJson(route('username.available', ['username' => 'x'.$i]))->assertOk();
        }
        $this->getJson(route('username.available', ['username' => 'again']))->assertStatus(429);
    }

    public function test_not_available_to_logged_in_users(): void
    {
        $this->actingAs(User::factory()->create())
            ->getJson(route('username.available', ['username' => 'x']))->assertStatus(302);
    }

    public function test_register_page_marks_its_availability_fetch_as_ajax(): void
    {
        // Without X-Requested-With, Laravel would record the JSON endpoint as the
        // "previous URL" and a failed registration would redirect back to raw JSON.
        $this->get(route('register'))->assertSee("'X-Requested-With': 'XMLHttpRequest'", false);
    }

    public function test_ajax_availability_checks_do_not_change_where_failed_forms_redirect_back_to(): void
    {
        $this->get(route('register'));
        $this->withHeaders(['X-Requested-With' => 'XMLHttpRequest'])
            ->getJson(route('username.available', ['username' => 'whatever']))->assertOk();

        $this->post(route('register.store'), ['name' => ''])
            ->assertRedirect(route('register'));
    }
}
