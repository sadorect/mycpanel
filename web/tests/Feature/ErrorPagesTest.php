<?php

namespace Tests\Feature;

use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Tests\TestCase;

class ErrorPagesTest extends TestCase
{
    use RefreshDatabase;

    public function test_a_signed_in_user_gets_the_404_inside_the_app(): void
    {
        $this->actingAs(User::factory()->create())->get('/no-such-page')
            ->assertNotFound()
            ->assertSee('Page not found')
            ->assertSee(route('sites'))            // the sidebar
            ->assertSee('Back to the dashboard');
    }

    public function test_a_guest_gets_the_404_on_its_own_with_a_way_to_sign_in(): void
    {
        $this->get('/no-such-page')
            ->assertNotFound()
            ->assertSee('Page not found')
            ->assertSee(route('login'))
            ->assertDontSee(route('sites'));       // no sidebar
    }

    public function test_the_apps_page_is_the_panels_and_a_missing_app_path_is_a_404_page(): void
    {
        $this->actingAs(User::factory()->create())->get('/apps')->assertOk();
        $this->actingAs(User::factory()->create())->get('/app/abc')->assertNotFound()->assertSee('Page not found');
    }

    public function test_a_403_stays_inside_the_app_for_a_signed_in_user(): void
    {
        $this->actingAs(User::factory()->create())->get(route('admin.users'))
            ->assertForbidden()
            ->assertSee('Not allowed')
            ->assertSee(route('sites'));
    }

    public function test_server_errors_do_not_need_the_database_or_the_session(): void
    {
        foreach ([500, 503, 419, 401] as $code) {
            $html = view("errors.{$code}")->render();
            $this->assertStringContainsString((string) $code, $html);
            $this->assertStringNotContainsString(route('sites'), $html, "$code must not use the sidebar");
        }
    }

    public function test_json_requests_still_get_json(): void
    {
        $this->getJson('/no-such-page')->assertNotFound()->assertJsonStructure(['message']);
    }
}
