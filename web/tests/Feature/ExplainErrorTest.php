<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Jobs\ExplainError;
use App\Livewire\Concerns\ExplainsErrors;
use App\Models\Alert;
use App\Models\Deployment;
use App\Models\Domain;
use App\Models\ErrorExplanation;
use App\Models\PanelSetting;
use App\Models\User;
use App\Services\Ai\AnthropicExplainer;
use App\Services\Ai\ClaudeWebExplainer;
use GuzzleHttp\Psr7\Response;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Livewire\Livewire;
use Psr\Http\Client\ClientInterface;
use Psr\Http\Message\RequestInterface;
use Psr\Http\Message\ResponseInterface;
use Tests\TestCase;

/** "Explain this error" (step 32). */
class ExplainErrorTest extends TestCase
{
    use RefreshDatabase;

    /** A fake Anthropic API. */
    private object $api;

    private array $answer = ['summary' => 'The site ran out of PHP memory.', 'likely_cause' => 'A plugin loads too much at once.',
        'fix_steps' => ['Raise memory_limit under PHP settings.', 'Turn off plugins one by one.'], 'who_can_fix' => 'site_owner', 'confidence' => 'high', 'notes' => ''];

    protected function setUp(): void
    {
        parent::setUp();
        $this->api = new class implements ClientInterface
        {
            public array $requests = [];

            public array $responses = [];

            public function sendRequest(RequestInterface $request): ResponseInterface
            {
                $this->requests[] = ['headers' => array_change_key_case($request->getHeaders()), 'uri' => (string) $request->getUri(), 'body' => json_decode((string) $request->getBody(), true)];

                return array_shift($this->responses) ?? new Response(500, [], '{"type":"error","error":{"type":"api_error","message":"no fake"}}');
            }
        };
        $this->app->instance(AnthropicExplainer::class, new AnthropicExplainer($this->api));
        Http::fake(fn (Request $r) => match (true) {
            str_contains($r->url(), '/v1/sites/logs') => Http::response(['domain' => 'shop.com', 'file' => 'php-error', 'size' => 10, 'partial' => false, 'lines' => [
                'PHP Fatal error:  Allowed memory size of 134217728 bytes exhausted in /home/shop/public_html/wp-includes/plugin.php on line 12',
                "define('DB_PASSWORD', 'hunter2');",
            ]]),
            str_contains($r->url(), '/v1/deploy/status') => Http::response(['log' => "npm ERR! missing script: build\nexit 1", 'next_offset' => 30]),
            default => null, // tests add their own fakes
        });
    }

    private function message(array $answer, string $stop = 'end_turn'): Response
    {
        return new Response(200, ['Content-Type' => 'application/json'], json_encode([
            'id' => 'msg_1', 'type' => 'message', 'role' => 'assistant', 'model' => 'claude-opus-5-5',
            'content' => [['type' => 'text', 'text' => json_encode($answer)]],
            'stop_reason' => $stop, 'stop_sequence' => null,
            'usage' => ['input_tokens' => 812, 'output_tokens' => 140],
        ]));
    }

    private function site(User $owner, string $name = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $name.'.com', 'owner_id' => $owner->id, 'system_user' => $name, 'php_version' => '8.4']);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function anthropicOn(): void
    {
        PanelSetting::put('ai.provider', 'anthropic');
        PanelSetting::put('ai.anthropic_key', 'sk-ant-test-123');
    }

    public function test_off_by_default_and_no_button(): void
    {
        $owner = User::factory()->create();
        $this->site($owner);
        Livewire::actingAs($owner)->test('pages::site-logs')->set('tab', 'logs')->set('file', 'php-error')
            ->assertDontSee('Explain these errors')
            ->call('explainError', 'log', 'shop.com', 'php-error')->assertSee('Explaining errors is turned off');
        $this->assertSame(0, ErrorExplanation::count());
    }

    public function test_a_log_is_explained_with_secrets_removed(): void
    {
        $this->anthropicOn();
        $this->api->responses[] = $this->message($this->answer);
        $owner = User::factory()->create();
        $this->site($owner);

        $page = Livewire::actingAs($owner)->test('pages::site-logs')->set('tab', 'logs')->set('file', 'php-error')
            ->assertSee('Explain these errors')
            ->call('explainError', 'log', 'shop.com', 'php-error', '')
            ->assertSee('The site ran out of PHP memory.')->assertSee('Raise memory_limit under PHP settings.')->assertSee('1 secret value removed');

        $e = ErrorExplanation::sole();
        $this->assertSame(['done', 'anthropic', 1], [$e->status, $e->provider, $e->redacted]);
        $this->assertSame(812, $e->usage['input_tokens']);
        $req = $this->api->requests[0];
        $this->assertStringEndsWith('/v1/messages', explode('?', $req['uri'])[0]);
        $this->assertSame(['Bearer sk-ant-test-123'], $req['headers']['authorization']);
        $this->assertStringContainsString('server-side-fallback-2026-07-01', implode(',', $req['headers']['anthropic-beta']));
        $b = $req['body'];
        $this->assertSame(['claude-opus-5-5', 'default', 'medium', 'json_schema'], [$b['model'], $b['fallbacks'], $b['output_config']['effort'], $b['output_config']['format']['type']]);
        $sent = $b['messages'][0]['content'];
        $this->assertStringContainsString('Allowed memory size', $sent);
        $this->assertStringContainsString('"php_version":"8.4"', $sent);
        $this->assertStringNotContainsString('hunter2', $sent);
        $this->assertStringNotContainsString('hunter2', json_encode($b));

        // the same text again: the earlier answer, no new call, not counted
        $page->call('explainError', 'log', 'shop.com', 'php-error', '')->assertSee('given earlier');
        $this->assertCount(1, $this->api->requests);
        $this->assertSame([false, true], ErrorExplanation::orderBy('id')->pluck('cached')->all());
    }

    public function test_the_monthly_cap_and_refusals(): void
    {
        $this->anthropicOn();
        PanelSetting::put('ai.monthly_cap', '1');
        $owner = User::factory()->create();
        $this->site($owner);
        $this->api->responses[] = $this->message($this->answer, 'refusal');
        Livewire::actingAs($owner)->test('pages::site-logs')->call('explainError', 'log', 'shop.com', 'error')->assertSee('The model declined');
        $this->assertSame('failed', ErrorExplanation::sole()->status); // failed ones do not count

        ErrorExplanation::query()->delete();
        $this->api->responses[] = $this->message($this->answer);
        Livewire::actingAs($owner)->test('pages::site-logs')->call('explainError', 'log', 'shop.com', 'error')->assertSee('The site ran out');
        Livewire::actingAs($owner)->test('pages::site-logs')->call('explainError', 'log', 'shop.com', 'php-slow')->assertSee('used this month');
        $this->assertSame(1, ErrorExplanation::count());
    }

    public function test_who_may_explain_what(): void
    {
        $this->anthropicOn();
        $owner = User::factory()->create();
        $d = $this->site($owner);
        $this->site(User::factory()->create(), 'other');

        Livewire::actingAs($owner)->test('pages::site-logs')->call('explainError', 'log', 'other.com', 'error')->assertForbidden();
        Livewire::actingAs($owner)->test('pages::site-logs')->call('explainError', 'log', 'shop.com', 'access')->assertStatus(422);
        Livewire::actingAs($owner)->test('pages::site-logs')->call('explainError', 'alert', '1')->assertForbidden();

        $ok = Deployment::forceCreate(['domain_id' => $d->id, 'trigger' => 'manual', 'status' => 'succeeded', 'branch' => 'main']);
        Livewire::actingAs($owner)->test('pages::site-logs')->call('explainError', 'deploy', (string) $ok->id)->assertSee('Only failed deploys');

        $bad = Deployment::forceCreate(['domain_id' => $d->id, 'trigger' => 'manual', 'status' => 'failed', 'branch' => 'main', 'error' => 'the build script failed (exit 1)']);
        $this->api->responses[] = $this->message($this->answer);
        Livewire::actingAs($owner)->test('pages::site-logs')->call('explainError', 'deploy', (string) $bad->id)->assertSee('The site ran out');
        $sent = $this->api->requests[0]['body']['messages'][0]['content'];
        $this->assertStringContainsString('the build script failed (exit 1)', $sent);
        $this->assertStringContainsString('npm ERR! missing script: build', $sent);

        $admin = User::factory()->admin()->create();
        $a = Alert::create(['key' => 'cert:shop.com', 'kind' => 'cert', 'severity' => 'warning', 'title' => 'Certificate renewal failed for shop.com',
            'message' => 'acme: urn:ietf:params:acme:error:dns', 'first_seen_at' => now(), 'last_seen_at' => now()]);
        $this->api->responses[] = $this->message($this->answer);
        Livewire::actingAs($admin)->test('pages::admin.alerts')->assertSee('Explain')->call('explainError', 'alert', (string) $a->id)->assertSee('The site ran out');
        $this->assertStringContainsString('server administrator', $this->api->requests[1]['body']['messages'][0]['content']);
    }

    public function test_claude_web_jobs(): void
    {
        PanelSetting::put('ai.provider', 'claude_web');
        PanelSetting::put('ai.claude_web_url', 'https://cw.example');
        PanelSetting::put('ai.claude_web_key', 'cwk_test');
        $owner = User::factory()->create();
        $this->site($owner);
        $polls = 0;
        Http::fake(function (Request $r) use (&$polls) {
            if ($r->method() === 'POST' && $r->url() === 'https://cw.example/api/v1/jobs') {
                return Http::response(['created' => true, 'job' => ['id' => 'job_1', 'status' => 'queued']], 202);
            }
            if ($r->url() === 'https://cw.example/api/v1/jobs/job_1') {
                return ++$polls < 2 ? Http::response(['job' => ['id' => 'job_1', 'status' => 'running']])
                    : Http::response(['job' => ['id' => 'job_1', 'status' => 'succeeded', 'result' => $this->answer + ['extra' => 'x'], 'usage' => ['cost_usd_estimate' => 0.012, 'secret_stuff' => 1]]]);
            }

            return Http::response(['detail' => 'unexpected'], 500);
        });

        Livewire::actingAs($owner)->test('pages::site-logs')->call('explainError', 'log', 'shop.com', 'php-error')->assertSee('Reading the error');
        $e = ErrorExplanation::sole();
        Http::assertSent(fn (Request $r) => $r->url() === 'https://cw.example/api/v1/jobs' && $r->hasHeader('Authorization', 'Bearer cwk_test')
            && $r['profile'] === 'error_explain' && $r['idempotency_key'] === 'mycpanel-explain-'.$e->id
            && str_contains($r['input']['text'], 'Allowed memory size') && $r['input']['context']['domain'] === 'shop.com');
        $this->assertSame('job_1', $e->fresh()->remote_id);

        foreach ([1, 2] as $_) {
            $job = (new ExplainError($e->id))->withFakeQueueInteractions();
            $job->handle(app(AnthropicExplainer::class), app(ClaudeWebExplainer::class));
        }
        $e->refresh();
        $this->assertSame('done', $e->status);
        $this->assertSame(['cost_usd_estimate' => 0.012], $e->usage);
        $this->assertArrayNotHasKey('extra', $e->result);
        Livewire::actingAs($owner)->test('pages::site-logs')->set('explanationId', $e->id)->assertSee('The site ran out of PHP memory.');
        // nobody else can open it
        Livewire::actingAs(User::factory()->create())->test('pages::site-logs')->set('explanationId', $e->id)->assertDontSee('The site ran out of PHP memory.');
    }

    public function test_admin_settings(): void
    {
        $admin = User::factory()->admin()->create();
        $page = Livewire::actingAs($admin)->test('pages::admin.ai')->assertSee('off')
            ->set('provider', 'anthropic')->call('save')->assertHasErrors('anthropicKey')
            ->set('anthropicKey', 'not-a-key')->call('save')->assertHasErrors('anthropicKey')
            ->set('anthropicKey', 'sk-ant-api03-abc_DEF')->set('model', 'claude-sonnet-5-5')->set('cap', 50)->call('save')->assertHasNoErrors()
            ->assertSet('anthropicKey', '');
        $this->assertSame(['anthropic', 'sk-ant-api03-abc_DEF', 'claude-sonnet-5-5', '50'],
            [PanelSetting::get('ai.provider'), PanelSetting::get('ai.anthropic_key'), PanelSetting::get('ai.model'), PanelSetting::get('ai.monthly_cap')]);
        $this->assertStringNotContainsString('sk-ant-api03', (string) \DB::table('panel_settings')->where('key', 'ai.anthropic_key')->value('value'));
        $page->assertDontSee('sk-ant-api03-abc_DEF');

        $profiles = [['name' => 'cv_extract']];
        Http::fake(['https://cw.example/api/v1/profiles' => function () use (&$profiles) {
            return Http::response(['profiles' => $profiles]);
        }]);
        $page->set('provider', 'claude_web')->set('claudeWebUrl', 'http://cw.example')->set('claudeWebKey', 'cwk_1')->call('save')->assertHasErrors('claudeWebUrl')
            ->set('claudeWebUrl', 'https://cw.example/')->call('save')->assertHasNoErrors()
            ->call('check')->assertSee('may not use the profile');
        $profiles = [['name' => 'cv_extract'], ['name' => 'error_explain']];
        $page->call('check')->assertSee('It works.');

        $page->call('forgetKeys');
        $this->assertNull(PanelSetting::get('ai.anthropic_key'));
        $this->assertNull(PanelSetting::get('ai.provider'));
        Livewire::actingAs(User::factory()->create())->test('pages::admin.ai')->assertForbidden();
    }

    /** In the browser $wire.x is the property when a property and a method share a name, so the button would do nothing. */
    public function test_no_property_hides_a_method_from_the_browser(): void
    {
        $trait = new \ReflectionClass(ExplainsErrors::class);
        $properties = array_map(fn ($p) => strtolower($p->getName()), $trait->getProperties(\ReflectionProperty::IS_PUBLIC));
        $methods = array_map(fn ($m) => strtolower($m->getName()), $trait->getMethods(\ReflectionMethod::IS_PUBLIC));
        $this->assertSame([], array_values(array_intersect($properties, $methods)));
    }
}
