<?php

namespace Tests\Feature;

use App\Models\User;
use App\Support\Docs;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Tests\TestCase;

/** The built-in user guide and the panel's branding. */
class DocsTest extends TestCase
{
    use RefreshDatabase;

    public function test_every_chapter_exists_and_renders(): void
    {
        foreach (array_keys(Docs::CHAPTERS) as $slug) {
            $this->assertFileExists(resource_path("docs/$slug.md"));
            $this->assertStringContainsString('<h1>', Docs::html($slug), $slug);
        }
        // nothing in resources/docs that the guide does not list
        $files = array_map(fn ($f) => basename($f, '.md'), glob(resource_path('docs/*.md')));
        $this->assertEqualsCanonicalizing(array_keys(Docs::CHAPTERS), $files);
    }

    public function test_links_between_chapters_point_to_chapters(): void
    {
        foreach (array_keys(Docs::CHAPTERS) as $slug) {
            preg_match_all('/<a href="([^"]+)"/', Docs::html($slug), $m);
            foreach ($m[1] as $href) {
                $this->assertArrayHasKey($href, Docs::CHAPTERS, "$slug links to $href");
            }
        }
    }

    public function test_customers_read_the_guide_without_admin_chapters(): void
    {
        $u = User::factory()->create();
        $this->actingAs($u)->get(route('docs'))->assertOk()->assertSee('Getting started')->assertSee(route('docs', 'api'))
            ->assertDontSee(route('docs', 'admin-server'));
        $this->actingAs($u)->get(route('docs', 'api'))->assertOk()->assertSee(url('/api/v1'));
        $this->actingAs($u)->get(route('docs', 'admin-server'))->assertNotFound();
        $this->actingAs($u)->get('/docs/nope')->assertNotFound();
    }

    public function test_admins_read_every_chapter(): void
    {
        $admin = User::factory()->admin()->create(['two_factor_confirmed_at' => now(), 'two_factor_secret' => encrypt('x')]);
        $this->actingAs($admin)->get(route('docs', 'admin-server'))->assertOk()->assertSee('Running the server');
    }

    public function test_sidebar_links_to_the_guide_and_not_to_the_starter_kit(): void
    {
        $this->actingAs(User::factory()->create())->get(route('dashboard'))->assertOk()
            ->assertSee(route('docs'))->assertDontSee('livewire-starter-kit')->assertDontSee('laravel.com/docs')->assertDontSee('Repository');
    }

    public function test_branding_has_no_laravel_defaults(): void
    {
        $this->assertSame('mycpanel', config('app.name'));
        $this->get(route('login'))->assertOk()->assertSee('<title>', false)->assertSee('mycpanel')->assertDontSee('Laravel');
        $this->assertStringNotContainsString('M17.2 5.633', file_get_contents(resource_path('views/components/app-logo-icon.blade.php')));
        $this->assertStringNotContainsString('M162.041', file_get_contents(public_path('favicon.svg')));
    }
}
