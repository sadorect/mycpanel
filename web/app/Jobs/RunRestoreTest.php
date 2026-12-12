<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Models\Alert;
use App\Models\RestoreTest;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use App\Services\Alerts\Alerts;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Throwable;

/**
 * Tests that a site's newest backup restores, without touching the site.
 * The agent does one backup, restore or test at a time: while another
 * runs, this waits its turn. A failed test is an alert for the owner and
 * admins; the next passing one resolves it.
 */
class RunRestoreTest implements ShouldQueue
{
    use Queueable;

    public int $tries = 40;

    public int $maxExceptions = 3;

    public int $timeout = 21900;

    public function __construct(public int $testId)
    {
        $this->onConnection(config('mycpanel.backups.connection'))->onQueue('backups');
    }

    public function handle(AgentClient $agent, Alerts $alerts): void
    {
        $test = RestoreTest::with('domain.owner')->find($this->testId);
        if (! $test || ! $test->isActive() || ! $test->domain) {
            return;
        }
        $test->forceFill(['status' => 'running'])->save();
        $domain = $test->domain;
        try {
            $res = $agent->verifyBackup($domain->domain, $test->destination);
        } catch (AgentException $e) {
            if ($e->getCode() === 409) {
                $test->forceFill(['status' => 'queued'])->save();
                $this->release(120);

                return;
            }
            if ($e->getCode() === 404) {
                // nothing to test is not a failed test (a missing backup is reported by the backups themselves)
                $test->forceFill(['status' => 'none', 'error' => $e->detail(), 'finished_at' => now()])->save();

                return;
            }
            if (! $e->isPermanent()) {
                $test->forceFill(['status' => 'queued'])->save();
                throw $e;
            }
            $this->fail($e);

            return;
        }
        $passed = ($res['status'] ?? '') === 'passed';
        $test->forceFill(['status' => $passed ? 'passed' : 'failed', 'backup_id' => $res['id'] ?? null, 'checks' => $res['checks'] ?? [],
            'error' => null, 'finished_at' => now()])->save();
        AuditLogger::record($passed ? 'backup.restore_test_passed' : 'backup.restore_test_failed', $domain->owner,
            ['domain' => $domain->domain, 'destination' => $test->destination, 'id' => $res['id'] ?? null], actor: $test->requested_by ? User::find($test->requested_by) : null);
        if ($passed) {
            $alerts->resolve('restore-test:'.$domain->domain);
        } else {
            $failed = collect($res['checks'] ?? [])->where('ok', false)->map(fn ($c) => $c['item'].': '.$c['detail'])->implode('; ');
            $this->alert($alerts, $test, $failed);
        }
    }

    public function failed(Throwable $e): void
    {
        $test = RestoreTest::with('domain.owner')->find($this->testId);
        if (! $test) {
            return;
        }
        $error = $e instanceof AgentException ? $e->detail() : $e->getMessage();
        $test->forceFill(['status' => 'failed', 'error' => mb_substr($error, 0, 4000), 'finished_at' => now()])->save();
        $this->alert(app(Alerts::class), $test, $error);
    }

    private function alert(Alerts $alerts, RestoreTest $test, string $why): void
    {
        if (! $test->domain) {
            return;
        }
        $alerts->raise('restore-test:'.$test->domain->domain, 'backup', Alert::WARNING,
            __('A backup of :d did not pass its restore test', ['d' => $test->domain->domain]),
            __('The newest :where backup:id could not be restored in a test: :e', ['where' => $test->destination === 's3' ? __('off-site') : __('local'),
                'id' => $test->backup_id ? ' ('.$test->backup_id.')' : '', 'e' => mb_substr($why, 0, 1500)]),
            $test->domain->owner);
    }
}
