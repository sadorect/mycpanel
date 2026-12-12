<?php

namespace Tests\Feature;

use App\Enums\DomainStatus;
use App\Jobs\RunBackup;
use App\Models\Alert;
use App\Models\BackupRun;
use App\Models\Domain;
use App\Models\RestoreTest;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\Http;
use Illuminate\Support\Facades\Queue;
use Tests\TestCase;

/** API read endpoints for assistants (step 31): alerts, status, errors, backups. */
class ApiStatusTest extends TestCase
{
    use RefreshDatabase;

    private function site(User $owner, string $user = 'shop'): Domain
    {
        $d = Domain::create(['domain' => $user.'.com', 'owner_id' => $owner->id, 'system_user' => $user, 'php_version' => '8.4']);
        $d->forceFill(['status' => DomainStatus::Active])->save();

        return $d;
    }

    private function alert(string $key, ?User $owner): Alert
    {
        return Alert::create(['key' => $key, 'kind' => 'backup', 'severity' => 'warning', 'title' => 'T '.$key, 'message' => 'M',
            'owner_id' => $owner?->id, 'first_seen_at' => now(), 'last_seen_at' => now()]);
    }

    public function test_alerts_and_status_show_only_the_owners(): void
    {
        $u = User::factory()->create();
        $d = $this->site($u);
        $this->site($other = User::factory()->create(), 'other');
        $this->alert('backup:shop.com', $u);
        $this->alert('cert:noshop.com', $u);
        $this->alert('backup:other.com', $other);
        $this->alert('disk:/', null);
        $this->alert('cert:shop.com', $u)->forceFill(['resolved_at' => now()])->save();
        BackupRun::create(['domain_id' => $d->id, 'kind' => 'backup', 'destination' => 'local'])->forceFill(['status' => 'done', 'backup_id' => '20261212-030000'])->save();
        RestoreTest::create(['domain_id' => $d->id, 'destination' => 'local'])->forceFill(['status' => 'passed', 'backup_id' => '20261212-030000'])->save();
        $t = $u->createToken('t', ['read'])->plainTextToken;

        $this->withToken($t)->getJson('/api/v1/alerts')->assertOk()->assertJsonCount(2, 'alerts');
        $this->withToken($t)->getJson('/api/v1/sites/shop.com/status')->assertOk()
            ->assertJsonPath('alerts.0.key', 'backup:shop.com')->assertJsonCount(1, 'alerts')
            ->assertJsonPath('last_backup.backup_id', '20261212-030000')->assertJsonPath('last_restore_test.status', 'passed')
            ->assertJsonPath('git_deploys', false)->assertJsonPath('last_deployment', null);
        $this->withToken($t)->getJson('/api/v1/sites/other.com/status')->assertNotFound();
    }

    public function test_errors_combine_both_logs(): void
    {
        Http::fake(fn (Request $r) => str_contains($r->url(), 'file=php-error')
            ? Http::response(['error' => 'no such log'], 404)
            : Http::response(['domain' => 'shop.com', 'file' => 'error', 'size' => 99, 'lines' => ['[error] AH01071: Got error'], 'partial' => false]));
        $u = User::factory()->create();
        $this->site($u);
        $this->withToken($u->createToken('t', ['read'])->plainTextToken)->getJson('/api/v1/sites/shop.com/errors?lines=20')->assertOk()
            ->assertJsonPath('logs.error.lines.0', '[error] AH01071: Got error')->assertJsonPath('logs.php-error.error', 'no such log');
        Http::assertSent(fn (Request $r) => str_contains($r->url(), 'lines=20'));
    }

    public function test_backups_list_and_back_up_now(): void
    {
        Queue::fake();
        Http::fake(['*' => Http::response(['backups' => [['id' => '20261212-030000', 'complete' => true]]])]);
        $u = User::factory()->create();
        $this->site($u);
        $read = $u->createToken('r', ['read'])->plainTextToken;
        $write = $u->createToken('w', ['read', 'write'])->plainTextToken;

        $this->withToken($read)->getJson('/api/v1/sites/shop.com/backups')->assertOk()->assertJsonPath('backups.0.id', '20261212-030000')
            ->assertJsonPath('restore_test', null);
        $this->withToken($read)->postJson('/api/v1/sites/shop.com/backups')->assertForbidden();
        $this->app['auth']->forgetGuards();
        $this->withToken($write)->postJson('/api/v1/sites/shop.com/backups', ['keep' => 3, 'databases' => false])->assertStatus(202)
            ->assertJsonPath('status', 'queued')->assertJsonPath('destination', 'local');
        Queue::assertPushed(RunBackup::class, fn ($j) => $j->keep === 3 && $j->includeDatabases === false);
        $this->withToken($write)->postJson('/api/v1/sites/shop.com/backups')->assertStatus(409);
        $this->withToken($write)->postJson('/api/v1/sites/shop.com/backups', ['destination' => 'ftp'])->assertUnprocessable();
    }
}
