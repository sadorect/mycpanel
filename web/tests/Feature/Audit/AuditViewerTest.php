<?php

namespace Tests\Feature\Audit;

use App\Models\AuditLog;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Livewire\Livewire;
use Tests\TestCase;

class AuditViewerTest extends TestCase
{
    use RefreshDatabase;

    public function test_only_admins_can_view_the_audit_log(): void
    {
        $this->get(route('admin.audit'))->assertRedirect(route('login'));
        $this->actingAs(User::factory()->create())->get(route('admin.audit'))->assertForbidden();
        Livewire::actingAs(User::factory()->create())->test('pages::admin.audit')->assertForbidden();
    }

    public function test_lists_entries_newest_first_with_nav_link(): void
    {
        $admin = User::factory()->admin()->create();
        AuditLog::create(['event' => 'auth.failed', 'metadata' => ['email' => 'first@example.com']]);
        AuditLog::create(['event' => 'auth.lockout', 'metadata' => ['email' => 'second@example.com']]);

        $this->actingAs($admin)->get(route('admin.audit'))
            ->assertOk()->assertSee('Audit log')->assertSeeInOrder(['second@example.com', 'first@example.com']);
    }

    public function test_filters_by_search_category_and_date(): void
    {
        $admin = User::factory()->admin()->create(['email' => 'boss@example.com']);
        AuditLog::query()->delete(); // drop the user.created noise; mass query delete is allowed (that is what pruning uses)
        AuditLog::create(['event' => 'auth.failed', 'metadata' => ['email' => 'alice@example.com'], 'created_at' => now()->subDays(10)]);
        AuditLog::create(['event' => 'user.disabled', 'subject_email' => 'bob@example.com', 'created_at' => now()]);

        $c = Livewire::actingAs($admin)->test('pages::admin.audit');
        $c->set('search', 'alice')->assertSee('auth.failed')->assertDontSee('user.disabled');
        $c->set('search', '')->set('category', 'user')->assertSee('user.disabled')->assertDontSee('auth.failed');
        $c->set('category', '')->set('from', now()->subDays(2)->toDateString())->assertSee('user.disabled')->assertDontSee('auth.failed');
        $c->set('from', '')->set('to', now()->subDays(5)->toDateString())->assertSee('auth.failed')->assertDontSee('user.disabled');
    }

    public function test_tampered_category_and_dates_are_ignored_rather_than_widening_or_breaking_the_query(): void
    {
        $admin = User::factory()->admin()->create();
        AuditLog::create(['event' => 'auth.failed']);

        Livewire::actingAs($admin)->test('pages::admin.audit')
            ->set('category', '%')->assertSee('auth.failed')
            ->set('category', '')->set('from', "2020-01-01' OR 1=1 --")->assertOk()->assertSee('auth.failed');
    }

    public function test_hostile_values_are_escaped(): void
    {
        $admin = User::factory()->admin()->create();
        AuditLog::create(['event' => 'auth.failed', 'metadata' => ['email' => '<script>alert(1)</script>'], 'user_agent' => 'x']);

        $html = $this->actingAs($admin)->get(route('admin.audit'))->getContent();
        $this->assertStringNotContainsString('<script>alert(1)</script>', $html);
        $this->assertStringContainsString('&lt;script&gt;', $html);
    }

    public function test_users_page_links_to_a_users_activity(): void
    {
        $admin = User::factory()->admin()->create();
        User::factory()->create(['email' => 'target@example.com']);

        $this->actingAs($admin)->get(route('admin.users'))->assertSee(route('admin.audit', ['search' => 'target@example.com']), false);
    }
}
