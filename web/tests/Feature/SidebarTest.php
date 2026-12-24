<?php

namespace Tests\Feature;

use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Support\Facades\Http;
use Tests\TestCase;

/** The main menu: sections that fold, only the one in use open. */
class SidebarTest extends TestCase
{
    use RefreshDatabase;

    protected function setUp(): void
    {
        parent::setUp();
        Http::fake(['agent/*' => Http::response([])]);
    }

    /** @return array<string, bool> section => open */
    private function sections(string $html): array
    {
        preg_match_all('/aria-expanded="(true|false)"\s+aria-controls="nav-([a-z]+)"/', $html, $m);

        return array_combine($m[2], array_map(fn ($v) => $v === 'true', $m[1]));
    }

    public function test_only_the_section_in_use_is_open(): void
    {
        $admin = User::factory()->admin()->create();
        $html = $this->actingAs($admin)->get(route('admin.plans'))->assertOk()->getContent();
        $this->assertSame(['websites' => false, 'services' => false, 'hosting' => true, 'server' => false], $this->sections($html));
        $this->assertSame(1, substr_count($html, 'aria-current="page"'));
        $this->assertMatchesRegularExpression('/id="nav-server"[^>]*hidden/', $html);
        $this->assertStringContainsString('data-current="admin.plans"', $html);

        // outside the sections: the first
        $html = $this->get(route('docs'))->assertOk()->getContent();
        $this->assertSame(['websites' => true, 'services' => false, 'hosting' => false, 'server' => false], $this->sections($html));
    }

    public function test_customers_get_no_administrator_menu(): void
    {
        $html = $this->actingAs(User::factory()->create())->get(route('dns'))->assertOk()->getContent();
        $this->assertSame(['websites' => false, 'services' => true], $this->sections($html));
        $this->assertStringNotContainsString('data-nav-item="admin.', $html);
        $this->assertStringNotContainsString('data-nav-alerts', $html);
    }
}
