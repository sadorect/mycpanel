<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Hosting\PlanLimits;
use App\Models\HostedDatabase;
use App\Models\User;
use App\Models\WordPressInstall;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Illuminate\Support\Facades\Cache;
use Throwable;

/**
 * Creates a MySQL database for the site's owner (it counts against their
 * plan), then has the agent install WordPress with it. If the install
 * fails, the database goes again. Runs once: a half-done install is rolled
 * back by the agent, not retried.
 */
class InstallWordPress implements ShouldQueue
{
    use Queueable;

    public int $tries = 1;

    public int $timeout = 1200;

    public function __construct(public int $installId)
    {
        // a long job: the queue whose workers wait for it
        $this->onConnection(config('mycpanel.backups.connection'))->onQueue('backups');
    }

    public function handle(AgentClient $agent, PlanLimits $limits): void
    {
        $install = WordPressInstall::with('domain.owner')->find($this->installId);
        if (! $install || $install->status !== 'pending') {
            return;
        }
        $install->forceFill(['status' => 'running'])->save();
        $domain = $install->domain;
        $owner = $domain->owner;

        if ($why = $limits->refusal($owner, 'databases')) {
            $this->fail($install, $why);

            return;
        }
        $name = $this->databaseName($domain->system_user);
        try {
            $created = $agent->createDatabase('mysql', $domain->system_user, $name);
        } catch (AgentException $e) {
            $this->fail($install, $e->detail());

            return;
        }
        if (empty($created['password'])) {
            $this->fail($install, __('The database :n already exists on the server.', ['n' => $name]));

            return;
        }
        $db = HostedDatabase::create(['engine' => 'mysql', 'name' => $name, 'owner_id' => $owner?->id, 'system_user' => $domain->system_user]);
        AuditLogger::record('database.created', $owner, ['engine' => 'mysql', 'name' => $name, 'for' => 'wordpress'], actor: $this->actor($install));
        Cache::forget('agent.db_list');
        $install->forceFill(['database' => $name])->save();

        try {
            $res = $agent->installWordPress($domain->domain, $install->title, $install->admin, $install->email,
                ['name' => $name, 'user' => $name, 'password' => $created['password'], 'host' => 'localhost']);
        } catch (AgentException $e) {
            $this->dropDatabase($agent, $db);
            $install->forceFill(['database' => null])->save();
            $this->fail($install, $e->detail());

            return;
        }
        $install->forceFill(['status' => 'done', 'url' => $res['url'] ?? null, 'version' => $res['version'] ?? null,
            'password' => $res['password'] ?? null, 'error' => null])->save();
        AuditLogger::record('wordpress.installed', $owner, ['domain' => $domain->domain, 'version' => $install->version,
            'admin' => $install->admin, 'database' => $name], actor: $this->actor($install));
    }

    public function failed(Throwable $e): void
    {
        if ($install = WordPressInstall::find($this->installId)) {
            $this->fail($install, $e instanceof AgentException ? $e->detail() : $e->getMessage());
        }
    }

    /** SYSUSER_wp, SYSUSER_wp2, ...: the first name not in use. */
    private function databaseName(string $user): string
    {
        for ($n = 1; ; $n++) {
            $name = $user.'_wp'.($n > 1 ? $n : '');
            if (! HostedDatabase::where('name', $name)->exists()) {
                return $name;
            }
        }
    }

    private function dropDatabase(AgentClient $agent, HostedDatabase $db): void
    {
        try {
            $agent->deleteDatabase($db->engine, $db->name);
            $db->delete();
            Cache::forget('agent.db_list');
        } catch (AgentException $e) {
            report($e); // the row stays, so the database can be deleted by hand
        }
    }

    private function fail(WordPressInstall $install, string $error): void
    {
        $install->forceFill(['status' => 'failed', 'error' => mb_substr($error, 0, 2000)])->save();
        AuditLogger::record('wordpress.install_failed', $install->owner, ['domain' => $install->domain?->domain, 'error' => mb_substr($error, 0, 255)], actor: $this->actor($install));
    }

    private function actor(WordPressInstall $install): ?User
    {
        return $install->requested_by ? User::find($install->requested_by) : null;
    }
}
