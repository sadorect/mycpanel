<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Models\AuditLog;
use App\Models\Domain;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Tests\TestCase;

/** Redirects, the preferred address, protected folders and error pages of a site. */
class SiteRulesTest extends TestCase
{
    use RefreshDatabase;

    private function site(User $owner, string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => $owner->id, 'system_user' => $user]);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function fakeAgent(array $rules = []): void
    {
        Http::fake([
            'agent/v1/domains/rules' => Http::response(['domain' => 'shop.com', 'status' => 'updated']),
            'agent/v1/domains' => Http::response([
                ['domain' => 'shop.com', 'user' => 'shop', 'rules' => $rules ?: null],
                ['domain' => 'other.com', 'user' => 'other'],
            ]),
        ]);
    }

    public function test_owner_sets_the_rules_of_own_sites(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $this->site(User::factory()->create(), 'other');
        $this->fakeAgent(['canonical' => 'bare', 'redirects' => [['from' => '/old', 'to' => '/new', 'code' => 301, 'prefix' => false]],
            'protected' => [['path' => '/admin', 'realm' => 'Staff', 'users' => [['name' => 'ann']]]], 'error_pages' => ['404' => '/404.html']]);

        $this->actingAs($owner)->get(route('site-rules'))->assertOk()
            ->assertSee('Redirects & access')->assertSee('shop.com')->assertDontSee('other.com');

        Livewire::actingAs($owner)->test('pages::site-rules')
            ->assertSet('canonical', 'bare')->assertSet('redirects.0.to', '/new')->assertSet('protected.0.users.0.saved', true)->assertSet('errorPages.404', '/404.html')
            ->call('addRedirect')->set('redirects.1.from', '/shop')->set('redirects.1.to', 'https://shop.example.net')->set('redirects.1.code', '302')->set('redirects.1.prefix', true)
            ->call('addUser', 0)->set('protected.0.users.1.name', 'bob')->set('protected.0.users.1.password', 'battery staple')
            ->set('errorPages.503', '/maintenance.html')
            ->call('save')->assertHasNoErrors();

        Http::assertSent(function (Request $r) {
            if (! str_ends_with($r->url(), '/v1/domains/rules')) {
                return false;
            }
            $body = json_decode($r->body(), true);
            $rules = $body['rules'];

            return $body['domain'] === 'shop.com' && $rules['canonical'] === 'bare'
                && $rules['redirects'][1] === ['from' => '/shop', 'to' => 'https://shop.example.net', 'code' => 302, 'prefix' => true]
                // the saved user keeps her password (none sent), the new one has his
                && $rules['protected'][0]['users'] === [['name' => 'ann'], ['name' => 'bob', 'password' => 'battery staple']]
                && $rules['error_pages'] === ['404' => '/404.html', '503' => '/maintenance.html'];
        });
        $log = AuditLog::where('event', 'site.rules')->first();
        $this->assertSame(['/admin'], $log->metadata['protected']);
        $this->assertStringNotContainsString('battery', json_encode($log->metadata));
    }

    public function test_empty_rules_go_as_objects_and_new_users_need_passwords(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $this->fakeAgent();
        Livewire::actingAs($owner)->test('pages::site-rules')
            ->call('addFolder')->set('protected.0.path', '/admin')->set('protected.0.users.0.name', 'ann')
            ->call('save')->assertHasErrors('protected.0.users.0.password')
            ->call('removeFolder', 0)->call('save')->assertHasNoErrors();
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/domains/rules') && str_contains($r->body(), '"rules":{}'));
    }

    public function test_agent_errors_are_shown_and_other_sites_refused(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $this->site(User::factory()->create(), 'other');
        Http::fake([
            'agent/v1/domains/rules' => Http::response(['error' => 'the certificate does not cover www.shop.com: add it to the certificate before making it the preferred name'], 400),
            'agent/v1/domains' => Http::response([['domain' => 'shop.com', 'user' => 'shop']]),
        ]);
        Livewire::actingAs($owner)->test('pages::site-rules')
            ->set('canonical', 'www')->call('save')
            ->assertSee('the certificate does not cover www.shop.com');
        Livewire::actingAs($owner)->test('pages::site-rules')->set('site', 'other.com')->assertForbidden();
    }

    private function fakeWebServer(string $kind, array $answer = ['status' => 'updated'], int $status = 200): void
    {
        Http::fake([
            'agent/v1/domains/htaccess' => Http::response($answer, $status),
            'agent/v1/domains' => Http::response([
                ['domain' => 'shop.com', 'user' => 'shop', 'web_server' => $kind],
                ['domain' => 'other.com', 'user' => 'other', 'web_server' => $kind, 'htaccess' => $kind === 'apache'],
            ]),
        ]);
    }

    public function test_an_admin_turns_htaccess_files_on_and_off_for_one_site(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $this->site(User::factory()->create(), 'other');
        $this->fakeWebServer('apache');

        Livewire::actingAs(User::factory()->admin()->create())->test('pages::site-rules', ['site' => 'shop.com'])->set('site', 'shop.com')
            ->assertSet('htaccess', false)->assertSeeHtml('data-test="htaccess"')->assertSee('Also on for: other.com')
            ->set('canonical', 'www')
            ->call('setHtaccess', true)->assertSet('htaccess', true)->assertSet('canonical', 'www')
            ->call('setHtaccess', false)->assertSet('htaccess', false);

        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/domains/htaccess') && json_decode($r->body(), true) === ['domain' => 'shop.com', 'on' => true]);
        $this->assertSame([true, false], AuditLog::where('event', 'site.htaccess')->orderBy('id')->get()->map(fn ($l) => $l->metadata['on'])->all());
    }

    public function test_customers_cannot_see_or_change_htaccess(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        $this->fakeWebServer('apache');

        Livewire::actingAs($owner)->test('pages::site-rules')
            ->assertSet('htaccess', null)->assertDontSeeHtml('data-test="htaccess"')
            ->call('setHtaccess', true)->assertForbidden();
        Http::assertNotSent(fn (Request $r) => str_ends_with($r->url(), '/v1/domains/htaccess'));
        $this->assertSame(0, AuditLog::where('event', 'site.htaccess')->count());
    }

    public function test_htaccess_is_not_offered_on_nginx_and_a_refusal_changes_nothing(): void
    {
        $this->site(User::factory()->create());
        $admin = User::factory()->admin()->create();
        $this->fakeWebServer('nginx', ['error' => 'nginx does not use .htaccess files: only Apache does'], 400);

        Livewire::actingAs($admin)->test('pages::site-rules')->assertSet('htaccess', null)->assertDontSeeHtml('data-test="htaccess"')
            ->call('setHtaccess', true)->assertSee('nginx does not use .htaccess files')->assertSet('htaccess', null);
        $this->assertSame(0, AuditLog::where('event', 'site.htaccess')->count());
    }
}
