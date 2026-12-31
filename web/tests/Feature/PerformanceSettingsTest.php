<?php

namespace Tests\Feature;

use App\Jobs\DeleteDatabase;
use App\Jobs\ExplainError;
use App\Jobs\InstallWordPress;
use App\Jobs\RunFileOperation;
use App\Models\Domain;
use App\Models\User;
use Illuminate\Foundation\Testing\RefreshDatabase;
use Illuminate\Http\Client\Request;
use Illuminate\Support\Facades\DB;
use Illuminate\Support\Facades\Http;
use ReflectionClass;
use Tests\TestCase;

class PerformanceSettingsTest extends TestCase
{
    use RefreshDatabase;

    /** A job still running when its queue's retry_after passes would be started a second time. */
    public function test_no_job_outlives_its_queue(): void
    {
        foreach (glob(app_path('Jobs/*.php')) as $file) {
            $timeout = (new ReflectionClass('App\\Jobs\\'.basename($file, '.php')))->getDefaultProperties()['timeout'] ?? 60;
            $source = file_get_contents($file);
            $queue = match (true) {
                str_contains($source, "onQueue('backups')") => 'backups',
                str_contains($source, "onQueue('long')") => 'long',
                default => 'database',
            };
            $this->assertGreaterThan($timeout, config("queue.connections.$queue.retry_after"), basename($file)." on $queue");
        }
    }

    public function test_long_jobs_do_not_hold_up_site_changes_or_wait_for_backups(): void
    {
        config(['mycpanel.long_jobs.connection' => 'long']);
        foreach ([new RunFileOperation(1, 'shop', 'copy', [], 't'), new InstallWordPress(1), new DeleteDatabase(1), new ExplainError(1)] as $job) {
            $this->assertSame(['long', 'long'], [$job->connection, $job->queue], $job::class);
        }
    }

    public function test_the_database_file_takes_readers_and_a_writer_together(): void
    {
        $file = tempnam(sys_get_temp_dir(), 'db');
        config(['database.connections.file' => ['database' => $file] + config('database.connections.sqlite')]);
        try {
            $this->assertSame('wal', DB::connection('file')->scalar('pragma journal_mode'));
            $this->assertSame(10000, (int) DB::connection('file')->scalar('pragma busy_timeout'));
        } finally {
            DB::purge('file');
            array_map(unlink(...), glob($file.'*'));
        }
    }

    /** "My sites" asks the agent once for everybody, but shows each owner only their own accounts. */
    public function test_my_sites_shares_the_agents_answer_without_mixing_owners(): void
    {
        $usage = ['disk_bytes' => 1024, 'files' => 10, 'disk_source' => 'quota', 'disk_measured' => now()->toIso8601String(), 'memory_bytes' => 1024, 'cpu_usec' => 1000, 'tasks' => 7];
        $limits = ['cpu_percent' => 0, 'memory_mb' => 0, 'tasks' => 0, 'disk_mb' => 0];
        $account = fn (string $u) => ['user' => $u, 'custom' => false, 'limits' => $limits, 'usage' => $usage];
        $sftp = fn (string $u) => ['user' => $u, 'enabled' => true, 'password_set' => false, 'keys' => [['type' => 'ssh-ed25519', 'fingerprint' => "SHA256:$u-key", 'comment' => '']]];
        Http::fake([
            'agent/v1/limits*' => Http::response(['accounts' => [$account('anna'), $account('bert')], 'quota' => true]),
            'agent/v1/sftp*' => Http::response(['accounts' => [$sftp('anna'), $sftp('bert')], 'passwords_allowed' => false]),
            '*' => Http::response([]),
        ]);
        // fixed names: a random one such as "Albert" would look like the other owner
        $owner = fn (string $n) => User::factory()->create(['name' => $n, 'username' => $n, 'email' => "$n@example.com"]);
        [$a, $b] = [$owner('first'), $owner('second')];
        Domain::create(['owner_id' => $a->id, 'domain' => 'anna.test', 'system_user' => 'anna']);
        Domain::create(['owner_id' => $b->id, 'domain' => 'bert.test', 'system_user' => 'bert']);

        $this->actingAs($a)->get(route('sites'))->assertOk()->assertSee('SHA256:anna-key')->assertDontSee('SHA256:bert-key')->assertDontSee('bert');
        $this->actingAs($b)->get(route('sites'))->assertOk()->assertSee('SHA256:bert-key')->assertDontSee('SHA256:anna-key')->assertDontSee('anna');
        $asked = fn (string $path) => count(Http::recorded(fn (Request $r) => str_contains($r->url(), $path)));
        $this->assertSame([1, 1], [$asked('/v1/limits'), $asked('/v1/sftp')]);
    }
}
