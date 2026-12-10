<?php

namespace Tests\Feature\Audit;

use App\Models\AuditLog;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Support\Facades\Notification;
use Livewire\Livewire;
use Tests\TestCase;

class AdminAuditTest extends TestCase
{
    use RefreshDatabase;

    private function last(string $event): AuditLog
    {
        return AuditLog::where('event', $event)->latest('id')->firstOrFail();
    }

    public function test_admin_actions_record_actor_and_subject(): void
    {
        Notification::fake();
        $admin = User::factory()->admin()->create();
        $user = User::factory()->unverified()->create();

        Livewire::actingAs($admin)->test('pages::admin.users')
            ->call('toggleActive', $user->id)
            ->call('setRole', $user->id, 'admin')
            ->call('resendVerification', $user->id)
            ->call('markVerified', $user->id)
            ->call('sendReset', $user->id);

        foreach (['user.disabled', 'user.role_changed', 'admin.verification_sent', 'user.email_verified', 'admin.reset_link_sent'] as $event) {
            $entry = $this->last($event);
            $this->assertSame($admin->id, $entry->actor_id, $event);
            $this->assertSame($user->id, $entry->subject_id, $event);
        }
        $this->assertSame(['from' => 'user', 'to' => 'admin'], $this->last('user.role_changed')->metadata);
    }

    public function test_changes_made_outside_the_ui_are_still_recorded(): void
    {
        $user = User::factory()->create(['email' => 'cli@example.com']);

        $this->artisan('mycpanel:make-admin', ['email' => 'cli@example.com'])->assertSuccessful();
        $user->forceFill(['is_active' => false])->save(); // e.g. tinker

        $promo = $this->last('user.role_changed');
        $this->assertNull($promo->actor_id, 'no logged-in actor for CLI changes');
        $this->assertSame($user->id, $promo->subject_id);
        $this->assertSame($user->id, $this->last('user.disabled')->subject_id);
    }

    public function test_email_change_is_recorded_with_old_and_new_values(): void
    {
        $user = User::factory()->create(['email' => 'old@example.com']);
        $user->update(['email' => 'new@example.com']);

        $this->assertSame(['from' => 'old@example.com', 'to' => 'new@example.com'], $this->last('user.email_changed')->metadata);
    }
}
