<?php

namespace Tests\Feature;

use App\Models\Alert;
use App\Models\PanelSetting;
use App\Models\User;
use App\Services\Alerts\Alerts;
use App\Services\Alerts\Telegram;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\ConnectionException;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Notification;
use Livewire\Livewire;
use Tests\TestCase;

/** Telegram alerts and the outside heartbeat (step 29). */
class TelegramHeartbeatTest extends TestCase
{
    use RefreshDatabase;

    private const TOKEN = '123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw1';

    /** @var list<array{method: string, body: array}> */
    private array $tg = [];

    private array $updates = [];

    private int $pingStatus = 200;

    protected function setUp(): void
    {
        parent::setUp();
        Notification::fake();
        Http::fake(function (Request $r) {
            if (str_starts_with($r->url(), Telegram::API.'/bot')) {
                [$token, $method] = explode('/', substr($r->url(), strlen(Telegram::API.'/bot')), 2);
                if ($token !== self::TOKEN) {
                    return Http::response(['ok' => false, 'description' => 'Unauthorized'], 401);
                }
                $this->tg[] = ['method' => $method, 'body' => json_decode($r->body(), true) ?? []];

                return match ($method) {
                    'getMe' => Http::response(['ok' => true, 'result' => ['username' => 'mycp_alerts_bot']]),
                    'sendMessage' => ($r['chat_id'] ?? '') === '999' ? Http::response(['ok' => false, 'description' => 'Bad Request: chat not found'], 400)
                        : Http::response(['ok' => true, 'result' => ['message_id' => 1]]),
                    'getUpdates' => Http::response(['ok' => true, 'result' => $this->updates]),
                    default => Http::response(['ok' => false, 'description' => 'Not Found'], 404),
                };
            }
            if (str_starts_with($r->url(), 'https://hc-ping.example/')) {
                return Http::response('OK', $this->pingStatus);
            }

            return Http::response(['error' => 'unexpected '.$r->url()], 500);
        });
    }

    private function sent(string $method): array
    {
        return array_values(array_map(fn ($c) => $c['body'], array_filter($this->tg, fn ($c) => $c['method'] === $method)));
    }

    private function setUpBot(): void
    {
        PanelSetting::put('telegram.token', self::TOKEN);
        PanelSetting::put('telegram.bot', 'mycp_alerts_bot');
    }

    public function test_admin_saves_a_checked_bot_and_tests_it(): void
    {
        $admin = User::factory()->admin()->create();
        Livewire::actingAs(User::factory()->create())->test('pages::admin.alerts')->assertForbidden();

        Livewire::actingAs($admin)->test('pages::admin.alerts')->set('telegramToken', 'nonsense')->call('saveTelegram')->assertHasErrors('telegramToken');
        Livewire::actingAs($admin)->test('pages::admin.alerts')->set('telegramToken', '123456789:AAHdqTcvCH1vGWJxfSeofSAs0K5PALDsaw2')->call('saveTelegram')
            ->assertHasErrors('telegramToken')->assertSee('Telegram refused: Unauthorized');
        $this->assertNull(PanelSetting::get('telegram.token'));

        Livewire::actingAs($admin)->test('pages::admin.alerts')->set('telegramToken', self::TOKEN)->set('telegramChat', '-1001234567890')
            ->call('saveTelegram')->assertHasNoErrors()->assertSee('@mycp_alerts_bot');
        $this->assertSame([self::TOKEN, 'mycp_alerts_bot', '-1001234567890'], [PanelSetting::get('telegram.token'), PanelSetting::get('telegram.bot'), PanelSetting::get('telegram.chat')]);
        // encrypted at rest, and not in the audit log
        $this->assertStringNotContainsString('AAHdq', (string) DB::table('panel_settings')->where('key', 'telegram.token')->value('value'));
        $this->assertStringNotContainsString('AAHdq', (string) DB::table('audit_logs')->pluck('metadata')->implode(' '));
        // saving again without a token keeps it
        Livewire::actingAs($admin)->test('pages::admin.alerts')->set('telegramChat', '')->call('saveTelegram')->assertHasNoErrors();
        $this->assertSame(self::TOKEN, PanelSetting::get('telegram.token'));
        $this->assertNull(PanelSetting::get('telegram.chat'));

        Livewire::actingAs($admin)->test('pages::admin.alerts')->call('testTelegram')->assertSee('No chat to send to');
        $admin->forceFill(['telegram_chat_id' => '4242'])->save();
        PanelSetting::put('telegram.chat', '999');
        Livewire::actingAs($admin)->test('pages::admin.alerts')->call('testTelegram')->assertSee('4242: sent')->assertSee('chat not found');

        Livewire::actingAs($admin)->test('pages::admin.alerts')->call('removeTelegram');
        $this->assertFalse(app(Telegram::class)->enabled());
    }

    public function test_alerts_go_to_admins_the_owner_and_the_group(): void
    {
        $this->setUpBot();
        PanelSetting::put('telegram.chat', '-100777');
        User::factory()->admin()->create()->forceFill(['telegram_chat_id' => '11'])->save();
        User::factory()->admin()->disabled()->create()->forceFill(['telegram_chat_id' => '12'])->save();
        User::factory()->admin()->create(); // not connected
        $owner = User::factory()->create();
        $owner->forceFill(['telegram_chat_id' => '21'])->save();
        User::factory()->create()->forceFill(['telegram_chat_id' => '31'])->save(); // another customer

        $alerts = app(Alerts::class);
        $alerts->raise('backup:shop.com', 'backup', Alert::CRITICAL, 'The backup of shop.com failed', 'tar: <x> & "y" failed', $owner);

        $msgs = $this->sent('sendMessage');
        $this->assertEqualsCanonicalizing(['11', '21', '-100777'], array_column($msgs, 'chat_id'));
        $this->assertStringContainsString('🔴 <b>Critical: The backup of shop.com failed</b>', $msgs[0]['text']);
        $this->assertStringContainsString('tar: &lt;x&gt; &amp; "y" failed', $msgs[0]['text']);
        $this->assertSame('HTML', $msgs[0]['parse_mode']);

        // a refresh is not sent again; resolving is
        $this->tg = [];
        $alerts->raise('backup:shop.com', 'backup', Alert::CRITICAL, 'The backup of shop.com failed', 'again', $owner);
        $this->assertSame([], $this->sent('sendMessage'));
        $alerts->resolve('backup:shop.com');
        $this->assertCount(3, $this->sent('sendMessage'));
        $this->assertStringStartsWith('✅ <b>Resolved', $this->sent('sendMessage')[0]['text']);
    }

    public function test_a_failing_telegram_never_breaks_alerts_or_leaks_the_token(): void
    {
        $this->setUpBot();
        User::factory()->admin()->create()->forceFill(['telegram_chat_id' => '11'])->save();
        Http::fake(fn () => throw new ConnectionException('cURL error 7: Failed to connect for '.Telegram::API.'/bot'.self::TOKEN.'/sendMessage'));
        try {
            app(Telegram::class)->send('11', 'x');
            $this->fail('no error');
        } catch (\RuntimeException $e) {
            $this->assertStringNotContainsString('AAHdq', $e->getMessage());
            $this->assertStringContainsString('could not be reached', $e->getMessage());
        }
        $alert = app(Alerts::class)->raise('agent', 'agent', Alert::CRITICAL, 'The agent does not answer', 'x');
        $this->assertNotNull($alert->notified_at);
    }

    public function test_a_person_connects_their_own_chat(): void
    {
        $user = User::factory()->create();
        $this->actingAs($user)->get(route('notifications.edit'))->assertOk()->assertSee('Telegram is not set up');
        $this->setUpBot();

        $page = Livewire::actingAs($user)->test('pages::settings.notifications')->call('connect');
        $code = $page->get('code');
        $this->assertMatchesRegularExpression('/^[A-Za-z0-9]{24}$/', $code);
        $page->assertSee('https://t.me/mycp_alerts_bot?start='.$code);

        // nothing yet; then someone else's code and this one arrive
        $page->call('check')->assertSet('code', $code);
        $other = str_repeat('B', 24);
        $this->updates = [
            ['update_id' => 500, 'message' => ['text' => '/start '.$other, 'chat' => ['id' => 77]]],
            ['update_id' => 501, 'message' => ['text' => '/start '.$code, 'chat' => ['id' => 55]]],
        ];
        $page->call('check')->assertSet('code', null)->assertSee('Connected.');
        $this->assertSame('55', $user->fresh()->telegram_chat_id);
        $this->assertSame(502, Cache::get('telegram.offset'));
        $this->assertSame(502, last($this->sent('getUpdates'))['offset'] ?? 502);
        $this->assertSame('55', (string) last($this->sent('sendMessage'))['chat_id']);
        // the other person's chat was kept for them
        $this->assertSame('77', Cache::get('telegram.start.'.$other));

        Livewire::actingAs($user)->test('pages::settings.notifications')->assertSee('Telegram is connected')->call('test')->assertSee('Sent.')
            ->call('disconnect');
        $this->assertNull($user->fresh()->telegram_chat_id);
    }

    public function test_the_heartbeat_is_pinged_and_failures_become_an_alert(): void
    {
        $admin = User::factory()->admin()->create();
        $this->artisan('mycpanel:heartbeat')->assertSuccessful(); // off: nothing happens
        Http::assertNothingSent();

        $this->pingStatus = 500;
        Livewire::actingAs($admin)->test('pages::admin.alerts')->set('heartbeatUrl', 'https://hc-ping.example/abc')->call('saveHeartbeat')->assertHasErrors('heartbeatUrl');
        Livewire::actingAs($admin)->test('pages::admin.alerts')->set('heartbeatUrl', 'ftp://x')->call('saveHeartbeat')->assertHasErrors('heartbeatUrl');
        $this->pingStatus = 200;
        Livewire::actingAs($admin)->test('pages::admin.alerts')->set('heartbeatUrl', 'https://hc-ping.example/abc')->call('saveHeartbeat')->assertHasNoErrors();
        $this->assertSame('https://hc-ping.example/abc', PanelSetting::get('heartbeat.url'));

        $this->artisan('mycpanel:heartbeat')->assertSuccessful();
        $this->assertTrue(Cache::get('heartbeat.ping')['ok']);
        Livewire::actingAs($admin)->test('pages::admin.alerts')->assertSee('last ping');

        $this->pingStatus = 503;
        for ($i = 0; $i < 9; $i++) {
            $this->artisan('mycpanel:heartbeat');
        }
        $this->assertSame(9, Cache::get('heartbeat.ping')['failures']);
        $this->assertFalse(Alert::open()->where('key', 'heartbeat')->exists());
        $this->artisan('mycpanel:heartbeat');
        $this->assertTrue(Alert::open()->where('key', 'heartbeat')->exists());
        Livewire::actingAs($admin)->test('pages::admin.alerts')->assertSee('10 failed ping(s) in a row, last: HTTP 503');

        $this->pingStatus = 200;
        $this->artisan('mycpanel:heartbeat');
        $this->assertFalse(Alert::open()->where('key', 'heartbeat')->exists());

        // turned off
        Livewire::actingAs($admin)->test('pages::admin.alerts')->set('heartbeatUrl', '')->call('saveHeartbeat')->assertHasNoErrors();
        $this->assertNull(PanelSetting::get('heartbeat.url'));
    }
}
