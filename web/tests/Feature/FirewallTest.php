<?php

namespace Tests\Feature;

use App\Models\AuditLog;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Tests\TestCase;

class FirewallTest extends TestCase
{
    use RefreshDatabase;

    private array $state = [];

    private function fakeAgent(): void
    {
        $this->state = ['settings' => ['enabled' => false, 'rules' => [], 'blocked' => []], 'live' => false, 'pending' => false, 'token' => null,
            'f2b' => ['enabled' => false, 'max_retry' => 5, 'find_min' => 10, 'ban_min' => 60, 'ignore_ips' => [], 'escalating' => true]];
        Http::fake(function (Request $r) {
            $path = parse_url($r->url(), PHP_URL_PATH);

            return match (true) {
                $path === '/v1/firewall' && $r->method() === 'GET' => Http::response(['settings' => $this->state['settings'], 'live' => $this->state['live'],
                    'managed' => [['port' => '22', 'proto' => 'tcp', 'why' => 'SSH and SFTP (always open)'], ['port' => '443', 'proto' => 'tcp', 'why' => 'websites (HTTPS)']],
                    'pending' => $this->state['pending'], 'token' => $this->state['token'],
                    'fail2ban' => ['installed' => true, 'running' => true, 'settings' => $this->state['f2b'],
                        'jails' => [['name' => 'sshd', 'why' => 'SSH and SFTP logins', 'failed' => 2, 'banned' => ['203.0.113.9'], 'running' => true]]]]),
                $path === '/v1/firewall' && $r['dry_run'] => Http::response(['status' => 'planned', 'steps' => ['allow incoming traffic only to 2 managed and 1 custom opening(s)'], 'ruleset' => "table inet mycpanel {\n}"]),
                $path === '/v1/firewall' => tap(Http::response($r['settings']['enabled'] ? ['status' => 'pending', 'token' => 'tok123'] : ['status' => 'disabled']), function () use ($r) {
                    if ($r['settings']['enabled']) {
                        [$this->state['pending'], $this->state['token'], $this->state['live']] = [true, 'tok123', true];
                        $this->state['next'] = $r['settings'];
                    } else {
                        [$this->state['live'], $this->state['settings']] = [false, $r['settings']];
                    }
                }),
                $path === '/v1/firewall/confirm' && $r['token'] === 'tok123' => tap(Http::response(['status' => 'confirmed']), function () {
                    [$this->state['pending'], $this->state['token'], $this->state['settings']] = [false, null, $this->state['next']];
                }),
                $path === '/v1/firewall/confirm' => Http::response(['error' => 'no firewall change is waiting'], 404),
                $path === '/v1/firewall/fail2ban' && $r['dry_run'] => Http::response(['status' => 'planned', 'steps' => ['write the jails sshd, mycpanel-panel']]),
                $path === '/v1/firewall/fail2ban' => tap(Http::response(['status' => 'applied']), fn () => $this->state['f2b'] = $r['settings']),
                $path === '/v1/firewall/unban' => Http::response(['status' => 'unbanned']),
                default => Http::response(['error' => 'unexpected '.$path], 500),
            };
        });
    }

    public function test_rules_are_previewed_applied_and_confirmed_by_the_next_request(): void
    {
        $this->fakeAgent();
        $admin = User::factory()->admin()->create();
        $page = Livewire::actingAs($admin)->test('pages::admin.firewall')
            ->assertSee('SSH and SFTP (always open)')->assertSee('Not filtering')
            ->set('enabled', true)->call('addRule')->set('rules.0.port', 'abc')->call('previewFirewall')->assertHasErrors('rules.0.port')
            ->set('rules.0.port', '3306')->set('rules.0.from', '198.51.100.7, 10.0.0.0/8')->set('rules.0.note', 'office DB')
            ->set('blocked', "203.0.113.9\n127.0.0.1")
            ->call('previewFirewall')->assertHasNoErrors()->assertSee('allow incoming traffic only to 2 managed')->assertSee('You are connecting from 127.0.0.1, which this would block');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/firewall') && $r->method() === 'POST' && $r['dry_run'] === true
            && $r['settings']['rules'] === [['port' => '3306', 'proto' => 'tcp', 'from' => ['198.51.100.7', '10.0.0.0/8'], 'note' => 'office DB']]
            && $r['settings']['blocked'] === ['203.0.113.9', '127.0.0.1']);

        $page->call('applyFirewall')->assertSet('token', 'tok123')->assertSee('If this page stops responding');
        Http::assertNotSent(fn (Request $r) => str_ends_with($r->url(), '/v1/firewall/confirm'));
        // the browser's follow-up request confirms
        $page->call('confirm')->assertSet('token', null)->assertSee('Filtering');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/firewall/confirm') && $r['token'] === 'tok123');
        $this->assertSame(['firewall.changed', 'firewall.confirmed'], AuditLog::where('event', 'like', 'firewall.%')->orderBy('id')->pluck('event')->all());
    }

    public function test_reloading_the_page_confirms_a_pending_change(): void
    {
        $this->fakeAgent();
        $this->state['pending'] = true;
        $this->state['token'] = 'tok123';
        $this->state['next'] = ['enabled' => true, 'rules' => [], 'blocked' => []];
        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.firewall')->assertSet('token', null);
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/firewall/confirm'));
    }

    public function test_fail2ban_settings_and_unban(): void
    {
        $this->fakeAgent();
        Livewire::actingAs(User::factory()->admin()->create())->test('pages::admin.firewall')
            ->set('f2bEnabled', true)->set('maxRetry', 0)->call('previewFail2ban')->assertHasErrors('maxRetry')
            ->set('maxRetry', 4)->set('ignoreIps', "198.51.100.7\n")->call('previewFail2ban')->assertHasNoErrors()->assertSee('write the jails')
            ->call('applyFail2ban')->assertSee('203.0.113.9')
            ->call('unban', '203.0.113.9');
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/firewall/fail2ban') && ! $r['dry_run'] && $r['settings']['max_retry'] === 4 && $r['settings']['ignore_ips'] === ['198.51.100.7']);
        Http::assertSent(fn (Request $r) => str_ends_with($r->url(), '/v1/firewall/unban') && $r['address'] === '203.0.113.9');
        $this->assertTrue(AuditLog::where('event', 'fail2ban.unbanned')->exists());
    }

    public function test_agent_without_firewall_says_how_to_enable_it(): void
    {
        Http::fake(['*' => Http::response(['error' => 'firewall management is not enabled'], 503)]);
        $this->actingAs(User::factory()->admin()->create())->get(route('admin.firewall'))->assertOk()->assertSee('start it with --firewall');
        $this->actingAs(User::factory()->create())->get(route('admin.firewall'))->assertForbidden();
    }
}
