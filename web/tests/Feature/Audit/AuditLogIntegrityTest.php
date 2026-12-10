<?php

namespace Tests\Feature\Audit;

use App\Audit\AuditLogger;
use App\Models\AuditLog;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Support\Facades\Schema;
use LogicException;
use Tests\TestCase;

class AuditLogIntegrityTest extends TestCase
{
    use RefreshDatabase;

    public function test_entries_cannot_be_edited_or_deleted_through_the_model(): void
    {
        AuditLogger::record('auth.login');
        $entry = AuditLog::firstOrFail();

        try {
            $entry->update(['event' => 'tampered']);
            $this->fail('update should throw');
        } catch (LogicException) {
        }

        try {
            $entry->delete();
            $this->fail('delete should throw');
        } catch (LogicException) {
        }

        $this->assertSame('auth.login', $entry->fresh()->event);
    }

    public function test_secret_looking_metadata_keys_are_dropped_even_when_nested(): void
    {
        AuditLogger::record('test.event', metadata: [
            'email' => 'a@example.com',
            'password' => 'p', 'new_password' => 'p', 'token' => 't', 'api_key' => 'k', 'recovery_codes' => ['c'], 'two_factor_secret' => 's',
            'nested' => ['ok' => 1, 'Password' => 'p'],
        ]);

        $this->assertSame(['email' => 'a@example.com', 'nested' => ['ok' => 1]], AuditLog::firstOrFail()->metadata);
    }

    public function test_long_values_are_truncated(): void
    {
        AuditLogger::record('test.event', metadata: ['email' => str_repeat('a', 1000)]);

        $this->assertLessThanOrEqual(258, strlen(AuditLog::firstOrFail()->metadata['email']));
    }

    public function test_prune_removes_only_entries_past_retention(): void
    {
        config(['mycpanel.audit.retention_days' => 30]);
        AuditLog::create(['event' => 'old', 'created_at' => now()->subDays(31)]);
        AuditLog::create(['event' => 'recent', 'created_at' => now()->subDays(29)]);

        $this->artisan('model:prune', ['--model' => [AuditLog::class]])->assertSuccessful();

        $this->assertSame(['recent'], AuditLog::pluck('event')->all());
    }

    public function test_prune_is_scheduled_daily(): void
    {
        $this->artisan('schedule:list')->expectsOutputToContain('model:prune')->assertSuccessful();
    }

    public function test_a_broken_audit_table_never_blocks_login(): void
    {
        $this->allowAuditFailures = true;
        $user = User::factory()->create();
        Schema::drop('audit_logs');

        $this->post(route('login.store'), ['email' => $user->email, 'password' => 'password'])->assertSessionHasNoErrors();

        $this->assertAuthenticatedAs($user);
        $this->assertGreaterThan(0, AuditLogger::$failures, 'the failure was reported, not silently lost');
    }
}
