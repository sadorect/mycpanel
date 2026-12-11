<?php

namespace Tests\Feature\Audit;

use App\Models\AuditLog;
use App\Models\User;
use App\Support\MathCaptcha;
use Illuminate\Auth\Notifications\ResetPassword;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Notification;
use Laravel\Fortify\Events\RecoveryCodesGenerated;
use Laravel\Fortify\Events\TwoFactorAuthenticationDisabled;
use Laravel\Fortify\Events\TwoFactorAuthenticationEnabled;
use Laravel\Passkeys\Events\PasskeyDeleted;
use Laravel\Passkeys\Events\PasskeyRegistered;
use Laravel\Passkeys\Passkey;
use Livewire\Livewire;
use Tests\TestCase;

class AuthAuditTest extends TestCase
{
    use RefreshDatabase;

    private function events(): array
    {
        return AuditLog::orderBy('id')->pluck('event')->all();
    }

    private function last(string $event): AuditLog
    {
        return AuditLog::where('event', $event)->latest('id')->firstOrFail();
    }

    public function test_successful_login_and_logout_are_recorded_with_ip_and_agent(): void
    {
        $user = User::factory()->create();

        $this->withHeader('User-Agent', 'TestBrowser/1.0')
            ->post(route('login.store'), ['email' => $user->email, 'password' => 'password']);
        $this->post(route('logout'));

        $login = $this->last('auth.login');
        $this->assertSame($user->id, $login->actor_id);
        $this->assertSame($user->id, $login->subject_id);
        $this->assertSame($user->email, $login->actor_email);
        $this->assertSame('127.0.0.1', $login->ip);
        $this->assertSame('TestBrowser/1.0', $login->user_agent);
        $this->assertSame($user->id, $this->last('auth.logout')->actor_id);
    }

    public function test_failed_login_records_the_email_but_never_the_password(): void
    {
        $user = User::factory()->create();

        $this->post(route('login.store'), ['email' => $user->email, 'password' => 'Wr0ng-Secret-Pw!']);
        $this->post(route('login.store'), ['email' => 'Nobody@Example.com', 'password' => 'Another-Secret-Pw!']);

        $failures = AuditLog::where('event', 'auth.failed')->orderBy('id')->get();
        $this->assertCount(2, $failures);
        $this->assertSame($user->id, $failures[0]->subject_id, 'known account is linked');
        $this->assertNull($failures[0]->actor_id, 'a failed login has no authenticated actor');
        $this->assertSame('nobody@example.com', $failures[1]->metadata['email']);
        $this->assertNull($failures[1]->subject_id);

        $everything = json_encode(DB::table('audit_logs')->get());
        $this->assertStringNotContainsString('Secret-Pw', $everything);
    }

    public function test_lockout_is_recorded(): void
    {
        $user = User::factory()->create();

        for ($i = 0; $i < 5; $i++) {
            $this->post(route('login.store'), ['email' => $user->email, 'password' => 'wrong'])->assertStatus(302);
        }
        for ($i = 0; $i < 10; $i++) {
            $this->post(route('login.store'), ['email' => $user->email, 'password' => 'wrong'])->assertStatus(429);
        }

        $this->assertSame($user->email, $this->last('auth.lockout')->metadata['email']);
        $this->assertSame(1, AuditLog::where('event', 'auth.lockout')->count(), 'one entry per window, not one per blocked request');
    }

    public function test_disabled_account_login_is_recorded_as_blocked_not_as_a_plain_failure(): void
    {
        $user = User::factory()->disabled()->create();

        $this->post(route('login.store'), ['email' => $user->email, 'password' => 'password']);

        $this->assertSame($user->id, $this->last('auth.login_blocked_disabled')->subject_id);
        $this->assertNotContains('auth.failed', $this->events());
        $this->assertNotContains('auth.login', $this->events());
    }

    public function test_captcha_failure_is_recorded(): void
    {
        config(['mycpanel.captcha.enabled' => true]);
        MathCaptcha::challenge();

        $this->post(route('login.store'), ['email' => 'bot@example.com', 'password' => 'x', 'captcha' => '999']);

        $entry = $this->last('auth.captcha_failed');
        $this->assertSame('login', $entry->metadata['path']);
        $this->assertSame('bot@example.com', $entry->metadata['email']);
    }

    public function test_registration_records_account_creation(): void
    {
        $this->post(route('register.store'), [
            'name' => 'New', 'username' => 'newbie', 'email' => 'new@example.com',
            'password' => 'password', 'password_confirmation' => 'password',
        ]);

        $created = $this->last('user.created');
        $this->assertSame('new@example.com', $created->subject_email);
        $this->assertSame(['role' => 'user', 'username' => 'newbie'], $created->metadata);
    }

    public function test_password_reset_via_emailed_link_is_recorded(): void
    {
        Notification::fake();
        $user = User::factory()->create();
        $this->post(route('password.email'), ['email' => $user->email]);

        Notification::assertSentTo($user, ResetPassword::class, function ($n) use ($user) {
            $this->post(route('password.update'), [
                'token' => $n->token, 'email' => $user->email, 'password' => 'new-password', 'password_confirmation' => 'new-password',
            ])->assertSessionHasNoErrors();

            return true;
        });

        $this->assertSame($user->id, $this->last('auth.password_reset')->subject_id);
        $this->assertStringNotContainsString('new-password', json_encode(DB::table('audit_logs')->get()));
    }

    public function test_password_change_in_settings_is_recorded(): void
    {
        $user = User::factory()->create();
        $this->actingAs($user);

        Livewire::test('pages::settings.security')
            ->set('current_password', 'password')->set('password', 'new-password')->set('password_confirmation', 'new-password')
            ->call('updatePassword')->assertHasNoErrors();

        $entry = $this->last('user.password_changed');
        $this->assertSame($user->id, $entry->actor_id);
        $this->assertSame($user->id, $entry->subject_id);
    }

    public function test_self_deletion_is_attributed_to_the_user_and_survives_the_deletion(): void
    {
        $user = User::factory()->create(['email' => 'gone@example.com']);
        $this->post(route('login.store'), ['email' => $user->email, 'password' => 'password']);

        Livewire::actingAs($user)->test('pages::settings.delete-user-modal')->set('password', 'password')->call('deleteUser');

        $this->assertNull($user->fresh());
        $deleted = $this->last('user.deleted');
        $this->assertSame('gone@example.com', $deleted->actor_email, 'attributed to the user despite logout happening first');
        $this->assertSame('gone@example.com', $deleted->subject_email);
        $this->assertNull($deleted->subject_id, 'FK is nulled on delete, the email snapshot remains');
        $this->assertNull($this->last('auth.login')->actor_id);
        $this->assertSame('gone@example.com', $this->last('auth.login')->actor_email, 'older entries keep their snapshot too');
    }

    public function test_two_factor_and_passkey_events_are_recorded(): void
    {
        $user = User::factory()->create();
        $this->actingAs($user);

        event(new TwoFactorAuthenticationEnabled($user));
        event(new TwoFactorAuthenticationDisabled($user));
        event(new RecoveryCodesGenerated($user));
        $passkey = new Passkey(['name' => 'Laptop']);
        event(new PasskeyRegistered($user, $passkey));
        event(new PasskeyDeleted($user, $passkey));

        $this->assertSame(
            ['security.2fa_enabled', 'security.2fa_disabled', 'security.recovery_codes_generated', 'security.passkey_added', 'security.passkey_removed'],
            AuditLog::where('event', 'like', 'security.%')->orderBy('id')->pluck('event')->all(),
        );
        $this->assertSame('Laptop', $this->last('security.passkey_added')->metadata['name']);
    }
}
