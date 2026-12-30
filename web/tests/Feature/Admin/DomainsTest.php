<?php

namespace Tests\Feature\Admin;

use App\Enums\DomainStatus;
use App\Jobs\CreateDomain;
use App\Jobs\DeleteDomain;
use App\Jobs\UpdateDomain;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Queue;
use Livewire\Livewire;
use Tests\TestCase;

class DomainsTest extends TestCase
{
    use RefreshDatabase;

    private function plan(string $status = 'planned'): array
    {
        return [
            'domain' => 'shop.example.com', 'user' => 'shop', 'status' => $status,
            'steps' => ['create system user shop', 'write apache config', 'test the apache configuration', 'reload apache2 if it is running'],
            'config' => "<VirtualHost *:80>\n    ServerName shop.example.com\n</VirtualHost>\n", 'notes' => [],
        ];
    }

    private function page(User $admin)
    {
        return Livewire::actingAs($admin)->test('pages::admin.domains');
    }

    public function test_access_control(): void
    {
        $this->get(route('admin.domains'))->assertRedirect(route('login'));
        $user = User::factory()->create();
        $this->actingAs($user)->get(route('admin.domains'))->assertForbidden();
        Livewire::actingAs($user)->test('pages::admin.domains')->assertForbidden();
    }

    public function test_system_user_suggestions(): void
    {
        $c = 'pages::admin.domains';
        $cls = get_class(Livewire::actingAs(User::factory()->admin()->create())->test($c)->instance());
        $this->assertSame('shop', $cls::suggestUser('shop.example.com'));
        $this->assertSame('s123', $cls::suggestUser('123.io'));
        $this->assertSame('absite', $cls::suggestUser('ab.com'));
        $this->assertSame('myshopverylongna', $cls::suggestUser('my-shop-very-long-name.com'));
    }

    public function test_preview_asks_the_agent_for_a_dry_run_and_shows_the_plan(): void
    {
        Http::fake(['agent/v1/domains' => Http::response($this->plan())]);
        $owner = User::factory()->create();

        $this->page(User::factory()->admin()->create())
            ->set('domain', ' Shop.Example.com ')->assertSet('systemUser', 'shop')->assertSet('domain', 'shop.example.com')
            ->set('ownerId', (string) $owner->id)
            ->call('previewCreate')
            ->assertHasNoErrors()
            ->assertSee('create system user shop')
            ->assertSee('&lt;VirtualHost *:80&gt;', false); // config is escaped

        Http::assertSent(fn (Request $r) => $r->url() === 'http://agent/v1/domains'
            && $r['dry_run'] === true && $r['domain'] === 'shop.example.com' && $r['user'] === 'shop');
        $this->assertSame(0, Domain::count(), 'a preview creates nothing');
    }

    public function test_validation_happens_before_calling_the_agent(): void
    {
        Http::fake();
        $owner = User::factory()->create();
        $admin = User::factory()->admin()->create();

        foreach ([
            ['domain', 'not a domain', 'domain'], ['domain', 'www.example.com', 'domain'], ['domain', '10.0.0.1', 'domain'],
            ['systemUser', 'Root!', 'systemUser'], ['systemUser', '1abc', 'systemUser'],
        ] as [$prop, $value, $errorKey]) {
            $this->page($admin)->set('domain', 'ok.example.com')->set('ownerId', (string) $owner->id)
                ->set($prop, $value)->call('previewCreate')->assertHasErrors($errorKey);
        }
        $this->page($admin)->set('domain', 'ok.example.com')->set('ownerId', '999999')->call('previewCreate')->assertHasErrors('ownerId');

        Http::assertNotSent(fn (Request $r) => $r->method() === 'POST'); // only the read-only PHP version lookup
    }

    public function test_a_system_user_cannot_be_shared_between_owners_and_domains_are_unique(): void
    {
        Http::fake();
        $alice = User::factory()->create();
        $bob = User::factory()->create();
        Domain::create(['domain' => 'alice.com', 'owner_id' => $alice->id, 'system_user' => 'alice']);
        $admin = User::factory()->admin()->create();

        $this->page($admin)->set('domain', 'bob.com')->set('ownerId', (string) $bob->id)->set('systemUser', 'alice')
            ->call('previewCreate')->assertHasErrors('systemUser');
        $this->page($admin)->set('domain', 'alice.com')->set('ownerId', (string) $alice->id)
            ->call('previewCreate')->assertHasErrors('domain');
        // the same owner may reuse their own system user for a second site
        Http::fake(['agent/*' => Http::response($this->plan())]);
        $this->page($admin)->set('domain', 'alice2.com')->set('ownerId', (string) $alice->id)->set('systemUser', 'alice')
            ->call('previewCreate')->assertHasNoErrors();
    }

    public function test_agent_refusal_is_shown_with_its_reason(): void
    {
        Http::fake(['agent/v1/domains' => Http::response(['error' => 'system user "shop" already exists and is not managed by mycpanel'], 409)]);

        $this->page(User::factory()->admin()->create())->set('domain', 'shop.example.com')->set('ownerId', (string) User::factory()->create()->id)
            ->call('previewCreate')->assertSee('not managed by mycpanel')->assertSet('preview', null);
    }

    public function test_create_requires_a_preview_then_queues_the_job_and_audits(): void
    {
        Queue::fake();
        Http::fake(['agent/v1/domains' => Http::response($this->plan())]);
        $owner = User::factory()->create();
        $admin = User::factory()->admin()->create();

        $this->page($admin)->set('domain', 'shop.example.com')->set('ownerId', (string) $owner->id)->call('create')->assertStatus(422);
        Queue::assertNothingPushed();

        $this->page($admin)->set('domain', 'shop.example.com')->set('ownerId', (string) $owner->id)
            ->call('previewCreate')->call('create')->assertSet('domain', '');

        $domain = Domain::sole();
        $this->assertSame(DomainStatus::Pending, $domain->status);
        $this->assertSame('shop', $domain->system_user);
        Queue::assertPushed(CreateDomain::class, fn ($job) => $job->domainId === $domain->id && $job->actorId === $admin->id);
        $this->assertSame($admin->id, AuditLog::where('event', 'domain.create_requested')->sole()->actor_id);
    }

    public function test_the_default_page_can_be_switched_off(): void
    {
        $this->fakeAgent(['agent/v1/domains' => Http::response($this->plan())]);
        $owner = (string) User::factory()->create()->id;
        $page = $this->page(User::factory()->admin()->create())->assertSet('defaultPage', true)
            ->set('domain', 'one.example.com')->set('ownerId', $owner)->call('previewCreate')->assertHasNoErrors();
        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && ! isset($r['blank_page']));

        // another choice needs another preview
        $page->set('defaultPage', false)->assertSet('preview', null)
            ->call('previewCreate')->call('create')->assertHasNoErrors()->assertSet('defaultPage', true);
        $this->assertTrue(Domain::sole()->blank_page);
        // the preview and the job (and so a retry) both ask for the blank page
        foreach ([true, false] as $dryRun) {
            Http::assertSent(fn (Request $r) => $r->method() === 'POST' && ($r['blank_page'] ?? false) === true && $r['dry_run'] === $dryRun);
        }
    }

    public function test_create_job_success_marks_active_and_audits_the_admin(): void
    {
        Http::fake(['agent/v1/domains' => Http::response($this->plan('created'))]);
        $admin = User::factory()->admin()->create();
        $owner = User::factory()->create();
        $domain = Domain::create(['domain' => 'shop.example.com', 'owner_id' => $owner->id, 'system_user' => 'shop']);

        CreateDomain::dispatchSync($domain->id, $admin->id);

        $this->assertSame(DomainStatus::Active, $domain->fresh()->status);
        Http::assertSent(fn (Request $r) => $r['dry_run'] === false);
        $entry = AuditLog::where('event', 'domain.created')->sole();
        $this->assertSame($admin->id, $entry->actor_id);
        $this->assertSame($owner->id, $entry->subject_id);
    }

    public function test_create_job_permanent_failure_records_the_reason_without_retrying(): void
    {
        Http::fake(['agent/v1/domains' => Http::response([
            'error' => 'the web server rejected the generated configuration; the change was rolled back',
            'output' => 'AH00526: Syntax error on line 3', 'rollback_incomplete' => false,
        ], 422)]);
        $domain = Domain::create(['domain' => 'shop.example.com', 'owner_id' => User::factory()->create()->id, 'system_user' => 'shop']);

        CreateDomain::dispatchSync($domain->id); // would throw if it asked for a retry

        $domain->refresh();
        $this->assertSame(DomainStatus::Failed, $domain->status);
        $this->assertStringContainsString('AH00526', $domain->last_error);
        $this->assertSame(1, AuditLog::where('event', 'domain.create_failed')->count());
    }

    public function test_create_job_transient_failure_is_retried(): void
    {
        Http::fake(['agent/v1/domains' => Http::response(['error' => 'internal error'], 500)]);
        $domain = Domain::create(['domain' => 'shop.example.com', 'owner_id' => User::factory()->create()->id, 'system_user' => 'shop']);

        $this->expectException(AgentException::class);
        try {
            (new CreateDomain($domain->id))->handle(app(AgentClient::class));
        } finally {
            $this->assertSame(DomainStatus::Pending, $domain->fresh()->status, 'left pending for the retry');
        }
    }

    public function test_create_job_final_failure_marks_failed(): void
    {
        $domain = Domain::create(['domain' => 'shop.example.com', 'owner_id' => User::factory()->create()->id, 'system_user' => 'shop']);

        (new CreateDomain($domain->id))->failed(new \RuntimeException('agent unreachable after 3 tries'));

        $this->assertSame(DomainStatus::Failed, $domain->fresh()->status);
    }

    public function test_job_ignores_rows_that_are_no_longer_pending(): void
    {
        Http::fake();
        $domain = Domain::create(['domain' => 'shop.example.com', 'owner_id' => null, 'system_user' => 'shop']);
        $domain->forceFill(['status' => DomainStatus::Active])->save();

        CreateDomain::dispatchSync($domain->id);

        Http::assertNothingSent();
    }

    public function test_retry_and_discard_only_apply_to_failed_entries(): void
    {
        Queue::fake();
        $admin = User::factory()->admin()->create();
        $failed = Domain::create(['domain' => 'f.com', 'owner_id' => null, 'system_user' => 'fff']);
        $failed->forceFill(['status' => DomainStatus::Failed, 'last_error' => 'x'])->save();
        $active = Domain::create(['domain' => 'a.com', 'owner_id' => null, 'system_user' => 'aaa']);
        $active->forceFill(['status' => DomainStatus::Active])->save();

        $this->page($admin)->call('retry', $active->id)->assertStatus(422);
        $this->page($admin)->call('discard', $active->id)->assertStatus(422);

        $this->page($admin)->call('retry', $failed->id);
        $this->assertSame(DomainStatus::Pending, $failed->fresh()->status);
        Queue::assertPushed(CreateDomain::class);

        $failed->refresh()->forceFill(['status' => DomainStatus::Failed])->save();
        $this->page($admin)->call('discard', $failed->id);
        $this->assertNull($failed->fresh());
        $this->assertNotNull($active->fresh());
    }

    public function test_delete_needs_the_typed_domain_and_shows_the_agents_plan(): void
    {
        Queue::fake();
        Http::fake(['agent/v1/domains/delete' => Http::response(['domain' => 'shop.example.com', 'status' => 'planned',
            'steps' => ['back up config', 'remove config', 'delete system user shop and its home directory (irreversible)'], 'notes' => []])]);
        $admin = User::factory()->admin()->create();
        $domain = Domain::create(['domain' => 'shop.example.com', 'owner_id' => null, 'system_user' => 'shop']);
        $domain->forceFill(['status' => DomainStatus::Active])->save();

        $c = $this->page($admin)->call('confirmDelete', $domain->id)->set('removeUser', true)
            ->assertSee('(irreversible)');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/delete') && $r['dry_run'] === true && $r['remove_user'] === true);

        $c->set('confirmText', 'shop.example')->call('delete')->assertHasErrors('confirmText');
        Queue::assertNothingPushed();

        $c->set('confirmText', 'shop.example.com')->call('delete')->assertHasNoErrors();
        $this->assertSame(DomainStatus::Deleting, $domain->fresh()->status);
        Queue::assertPushed(DeleteDomain::class, fn ($j) => $j->removeUser === true && $j->actorId === $admin->id);
    }

    public function test_delete_job_outcomes(): void
    {
        $make = function (string $name) {
            $d = Domain::create(['domain' => $name, 'owner_id' => null, 'system_user' => 'shop']);
            $d->forceFill(['status' => DomainStatus::Deleting])->save();

            return $d;
        };

        Http::fake([
            'agent/v1/domains/delete' => Http::sequence()
                ->push(['status' => 'deleted', 'notes' => []])
                ->push(['error' => 'x.com is not managed by mycpanel'], 404)
                ->push(['error' => 'the web server rejected the generated configuration; the change was rolled back', 'output' => 'bad'], 422),
        ]);

        $ok = $make('ok.com');
        DeleteDomain::dispatchSync($ok->id, true);
        $this->assertNull($ok->fresh(), 'deleted on success');

        $gone = $make('gone.com');
        DeleteDomain::dispatchSync($gone->id);
        $this->assertNull($gone->fresh(), 'a 404 means it is already gone');

        $bad = $make('bad.com');
        DeleteDomain::dispatchSync($bad->id);
        $this->assertSame(DomainStatus::Active, $bad->fresh()->status, 'a rolled-back delete leaves the site live');
        $this->assertStringContainsString('Delete failed', $bad->fresh()->last_error);

        $this->assertSame(2, AuditLog::where('event', 'domain.deleted')->count());
        $this->assertSame(1, AuditLog::where('event', 'domain.delete_failed')->count());
    }

    public function test_page_polls_only_while_something_is_in_progress(): void
    {
        $admin = User::factory()->admin()->create();
        $d = Domain::create(['domain' => 'a.com', 'owner_id' => null, 'system_user' => 'aaa']);
        $this->actingAs($admin)->get(route('admin.domains'))->assertSee('wire:poll.3s', false);

        $d->forceFill(['status' => DomainStatus::Active])->save();
        $this->actingAs($admin)->get(route('admin.domains'))->assertDontSee('wire:poll.3s', false);
    }

    public function test_owners_see_only_their_own_sites(): void
    {
        $alice = User::factory()->create();
        $bob = User::factory()->create();
        Domain::create(['domain' => 'alice.com', 'owner_id' => $alice->id, 'system_user' => 'alice']);
        Domain::create(['domain' => 'bob.com', 'owner_id' => $bob->id, 'system_user' => 'bobby']);

        $this->actingAs($alice)->get(route('sites'))->assertOk()->assertSee('alice.com')->assertDontSee('bob.com')
            ->assertSee('/home/alice/domains/alice.com/public_html');
        $this->get(route('sites'))->assertOk(); // still logged in as alice
        auth()->logout();
        $this->get(route('sites'))->assertRedirect(route('login'));
    }

    // ---- PHP-FPM ----

    private function fakeAgent(array $routes = []): void
    {
        Http::fake($routes + ['agent/v1/php' => Http::response(['versions' => ['8.2', '8.3']])]);
    }

    private function active(string $name, ?string $php = null, string $webDir = ''): Domain
    {
        $d = Domain::create(['domain' => $name, 'owner_id' => User::factory()->create()->id, 'system_user' => 'shop', 'php_version' => $php, 'web_dir' => $webDir]);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    public function test_php_defaults_to_the_newest_installed_version_and_is_sent_to_the_agent(): void
    {
        Queue::fake();
        $this->fakeAgent(['agent/v1/domains' => Http::response($this->plan() + ['pool_config' => "[shop]\nuser = shop\n"])]);
        $admin = User::factory()->admin()->create();

        $c = $this->page($admin)->assertSet('php', '8.3')->assertSee('PHP 8.2')
            ->set('domain', 'shop.example.com')->set('ownerId', (string) User::factory()->create()->id)->set('webDir', ' /Public/ ')
            ->call('previewCreate')->assertHasNoErrors()->assertSet('webDir', 'public')
            ->assertSee('Generated PHP-FPM pool');
        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && $r['php'] === '8.3' && $r['web_dir'] === 'public' && $r['dry_run'] === true);

        $c->call('create');
        $d = Domain::sole();
        $this->assertSame('8.3', $d->php_version);
        $this->assertSame('public', $d->web_dir);
        $this->assertSame('/home/shop/domains/shop.example.com/public_html/public', $d->docRoot());
    }

    public function test_static_sites_and_validation_of_php_and_web_dir(): void
    {
        Queue::fake();
        $this->fakeAgent(['agent/v1/domains' => Http::response($this->plan())]);
        $admin = User::factory()->admin()->create();
        $owner = (string) User::factory()->create()->id;

        $this->page($admin)->set('domain', 'a.com')->set('ownerId', $owner)->set('php', '7.4')->call('previewCreate')->assertHasErrors('php');
        foreach (['../etc', 'a//b', 'a/b/c/d/e', 'pub lic'] as $bad) {
            $this->page($admin)->set('domain', 'a.com')->set('ownerId', $owner)->set('webDir', $bad)->call('previewCreate')->assertHasErrors('webDir');
        }
        $this->page($admin)->set('domain', 'a.com')->set('ownerId', $owner)->set('php', '')->call('previewCreate')->assertHasNoErrors()->call('create');
        $this->assertNull(Domain::sole()->php_version);
        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && $r['php'] === '');
    }

    public function test_when_the_agent_reports_no_php_only_static_sites_are_offered(): void
    {
        Http::fake(['agent/v1/php' => Http::response(['versions' => []])]);
        $this->page(User::factory()->admin()->create())->assertSet('php', '')->assertSee('only static sites can be created');
    }

    public function test_retrying_a_failed_create_keeps_its_php_settings(): void
    {
        $this->fakeAgent(['agent/v1/domains' => Http::response($this->plan('created'))]);
        $d = Domain::create(['domain' => 'shop.com', 'owner_id' => null, 'system_user' => 'shop', 'php_version' => '8.2', 'web_dir' => 'public']);

        CreateDomain::dispatchSync($d->id);

        Http::assertSent(fn (Request $r) => $r->method() === 'POST' && $r['php'] === '8.2' && $r['web_dir'] === 'public' && $r['dry_run'] === false);
    }

    public function test_settings_change_needs_a_preview_then_queues_an_update(): void
    {
        Queue::fake();
        $this->fakeAgent(['agent/v1/domains/update' => Http::response(['domain' => 'shop.com', 'status' => 'planned',
            'steps' => ['write PHP 8.3 FPM pool', 'rewrite nginx config'], 'notes' => []])]);
        $admin = User::factory()->admin()->create();
        $d = $this->active('shop.com', '8.2');

        $c = $this->page($admin)->call('editSettings', $d->id)->assertSet('editPhp', '8.2')
            ->set('editPhp', '8.3')->set('editWebDir', 'public');
        $c->call('applyUpdate')->assertStatus(422);
        Queue::assertNothingPushed();

        $c = $this->page($admin)->call('editSettings', $d->id)->set('editPhp', '8.3')->set('editWebDir', 'public')
            ->call('previewUpdate')->assertSee('write PHP 8.3 FPM pool')->call('applyUpdate');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/update') && $r['dry_run'] === true && $r['php'] === '8.3');
        $this->assertSame(DomainStatus::Updating, $d->fresh()->status);
        $this->assertSame('8.2', $d->fresh()->php_version, 'the row keeps describing what is live until the job succeeds');
        Queue::assertPushed(UpdateDomain::class, fn ($j) => $j->php === '8.3' && $j->webDir === 'public' && $j->actorId === $admin->id);

        $this->page($admin)->call('editSettings', $d->id)->assertStatus(422); // busy rows cannot be edited
        $d->refresh()->forceFill(['status' => DomainStatus::Active])->save();
        $this->page($admin)->call('editSettings', $d->id)->set('editPhp', '9.9')->call('previewUpdate')->assertHasErrors('editPhp');
    }

    public function test_update_job_outcomes(): void
    {
        $this->fakeAgent(['agent/v1/domains/update' => Http::sequence()
            ->push(['status' => 'updated', 'notes' => []])
            ->push(['error' => 'the web server rejected the generated configuration; the change was rolled back', 'output' => 'php-fpm 8.3: bad'], 422)
            ->push(['error' => 'internal'], 500)]);

        $ok = $this->active('ok.com', null);
        $ok->forceFill(['status' => DomainStatus::Updating])->save();
        UpdateDomain::dispatchSync($ok->id, '8.3', 'public');
        $ok->refresh();
        $this->assertSame([DomainStatus::Active, '8.3', 'public', null], [$ok->status, $ok->php_version, $ok->web_dir, $ok->last_error]);
        $this->assertSame(['php' => null, 'web_dir' => '', 'php_settings' => null], AuditLog::where('event', 'domain.updated')->sole()->metadata['from']);

        $bad = $this->active('bad.com', '8.2');
        $bad->forceFill(['status' => DomainStatus::Updating])->save();
        UpdateDomain::dispatchSync($bad->id, '8.3');
        $bad->refresh();
        $this->assertSame([DomainStatus::Active, '8.2'], [$bad->status, $bad->php_version], 'rolled back: site stays up on its old settings');
        $this->assertStringContainsString('php-fpm 8.3: bad', $bad->last_error);

        $down = $this->active('down.com', '8.2');
        $down->forceFill(['status' => DomainStatus::Updating])->save();
        try {
            (new UpdateDomain($down->id, '8.3'))->handle(app(AgentClient::class));
            $this->fail('a 5xx must be retried');
        } catch (AgentException) {
        }
        $this->assertSame(DomainStatus::Updating, $down->fresh()->status);
        (new UpdateDomain($down->id, '8.3'))->failed(new \RuntimeException('gave up'));
        $this->assertSame(DomainStatus::Active, $down->fresh()->status);
        $this->assertSame(2, AuditLog::where('event', 'domain.update_failed')->count());
    }

    public function test_my_sites_shows_php_and_the_real_web_root(): void
    {
        $alice = User::factory()->create();
        Domain::create(['domain' => 'alice.com', 'owner_id' => $alice->id, 'system_user' => 'alice', 'php_version' => '8.3', 'web_dir' => 'public']);
        Domain::create(['domain' => 'static.com', 'owner_id' => $alice->id, 'system_user' => 'alice']);

        $this->actingAs($alice)->get(route('sites'))->assertSee('PHP 8.3 (runs as alice)')->assertSee('/home/alice/domains/alice.com/public_html/public')
            ->assertSee('Static site (no PHP)');
    }
}
