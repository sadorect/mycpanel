<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Hosting\PlanLimits;
use App\Jobs\InstallWordPress;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Models\Plan;
use App\Models\User;
use App\Models\WordPressInstall;
use App\Services\Agent\AgentClient;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Queue;
use Livewire\Livewire;
use Tests\TestCase;

/** One-click WordPress. */
class WordPressTest extends TestCase
{
    use RefreshDatabase;

    private function site(User $owner, string $user = 'shop', ?string $php = '8.4'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => $owner->id, 'system_user' => $user, 'php_version' => $php]);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function runJob(int $id): void
    {
        app(InstallWordPress::class, ['installId' => $id])->handle(app(AgentClient::class), app(PlanLimits::class));
    }

    public function test_owner_starts_an_install_on_own_php_sites_only(): void
    {
        Queue::fake();
        $owner = User::factory()->create();
        $this->site($owner);
        $this->site($owner, 'static', null);
        $this->site(User::factory()->create(), 'other');

        $this->actingAs($owner)->get(route('wordpress'))->assertOk()->assertSee('shop.com')->assertDontSee('static.com')->assertDontSee('other.com');

        Livewire::actingAs($owner)->test('pages::wordpress')->set('site', 'other.com')->set('title', 'X')->call('install')->assertForbidden();
        Livewire::actingAs($owner)->test('pages::wordpress')->set('admin', 'ann smith')->set('title', 'X')->call('install')->assertHasErrors('admin');
        Livewire::actingAs($owner)->test('pages::wordpress')->assertSet('site', 'shop.com')->set('title', 'Ann\'s shop')->set('admin', 'ann')
            ->call('install')->assertHasNoErrors();

        $install = WordPressInstall::sole();
        $this->assertSame(['pending', 'Ann\'s shop', 'ann', $owner->email], [$install->status, $install->title, $install->admin, $install->email]);
        Queue::assertPushed(InstallWordPress::class, fn ($j) => $j->installId === $install->id);
        // not twice at once
        Livewire::actingAs($owner)->test('pages::wordpress')->set('title', 'Again')->call('install')->assertHasErrors('site');
    }

    public function test_the_job_creates_a_database_installs_and_shows_the_password_once(): void
    {
        $owner = User::factory()->create();
        $d = $this->site($owner);
        HostedDatabase::create(['engine' => 'mysql', 'name' => 'shop_wp', 'owner_id' => $owner->id, 'system_user' => 'shop']);
        Http::fake([
            'agent/v1/databases' => Http::response(['status' => 'created', 'password' => 'Db-Pass-123']),
            'agent/v1/wordpress/install' => Http::response(['domain' => 'shop.com', 'version' => '7.2', 'url' => 'https://shop.com',
                'admin_url' => 'https://shop.com/wp-admin/', 'admin' => 'ann', 'password' => 'Wp-Admin-Pass-xyz']),
        ]);
        $install = WordPressInstall::create(['domain_id' => $d->id, 'owner_id' => $owner->id, 'title' => 'Shop', 'admin' => 'ann', 'email' => 'ann@example.net']);

        $this->runJob($install->id);

        $install->refresh();
        $this->assertSame(['done', '7.2', 'https://shop.com', 'shop_wp2'], [$install->status, $install->version, $install->url, $install->database]);
        $this->assertTrue(HostedDatabase::where('name', 'shop_wp2')->where('owner_id', $owner->id)->exists());
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/wordpress/install') && $r['db'] === ['name' => 'shop_wp2', 'user' => 'shop_wp2', 'password' => 'Db-Pass-123', 'host' => 'localhost']);
        // kept encrypted until shown
        $this->assertStringNotContainsString('Wp-Admin-Pass', (string) DB::table('wordpress_installs')->value('password'));

        Livewire::actingAs(User::factory()->create())->test('pages::wordpress')->call('reveal', $install->id)->assertForbidden();
        Livewire::actingAs($owner)->test('pages::wordpress')->assertSee('Show admin password')
            ->call('reveal', $install->id)->assertSet('revealed.password', 'Wp-Admin-Pass-xyz')->assertSee('Wp-Admin-Pass-xyz');
        $this->assertNull($install->fresh()->password);
        Livewire::actingAs($owner)->test('pages::wordpress')->assertDontSee('Show admin password')->call('reveal', $install->id)->assertNotFound();
    }

    public function test_a_failed_install_drops_its_database(): void
    {
        $owner = User::factory()->create();
        $d = $this->site($owner);
        Http::fake([
            'agent/v1/databases' => Http::response(['status' => 'created', 'password' => 'Db-Pass-123']),
            'agent/v1/wordpress/install' => Http::response(['error' => 'the web folder /domains/shop.com/public_html is not empty (notes.txt)'], 409),
            'agent/v1/databases/delete' => Http::response(['status' => 'deleted']),
        ]);
        $install = WordPressInstall::create(['domain_id' => $d->id, 'owner_id' => $owner->id, 'title' => 'Shop', 'admin' => 'ann', 'email' => 'ann@example.net']);

        $this->runJob($install->id);

        $install->refresh();
        $this->assertSame('failed', $install->status);
        $this->assertStringContainsString('not empty (notes.txt)', $install->error);
        $this->assertNull($install->database);
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/databases/delete') && $r['name'] === 'shop_wp');
        $this->assertFalse(HostedDatabase::where('name', 'shop_wp')->exists());
        Livewire::actingAs($owner)->test('pages::wordpress')->assertSee('Failed')->assertSee('not empty (notes.txt)');
    }

    public function test_the_plan_must_allow_another_database(): void
    {
        Http::fake();
        $plan = Plan::create(['name' => 'Tiny', 'max_databases' => 0]);
        $owner = User::factory()->create();
        $owner->forceFill(['plan_id' => $plan->id])->save();
        $d = $this->site($owner);

        Livewire::actingAs($owner)->test('pages::wordpress')->set('title', 'Shop')->call('install')->assertHasErrors('site');
        $this->assertSame(0, WordPressInstall::count());

        $install = WordPressInstall::create(['domain_id' => $d->id, 'owner_id' => $owner->id, 'title' => 'Shop', 'admin' => 'ann', 'email' => 'ann@example.net']);
        $this->runJob($install->id);
        $this->assertSame('failed', $install->fresh()->status);
        Http::assertNothingSent();
    }
}
