<?php

namespace App\Jobs;

use App\Audit\AuditLogger;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Models\VirtualminImport;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Contracts\Queue\ShouldQueue;
use Illuminate\Foundation\Queue\Queueable;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\DB;
use Throwable;

/**
 * Runs one step of a Virtualmin import on the agent: analyze (reads the
 * whole backup), preview (the steps an apply would take), apply (journaled;
 * the agent undoes a failed apply itself) or rollback. A successful apply
 * adds the sites and databases to the panel; a rollback removes them.
 */
class RunImport implements ShouldQueue
{
    use Queueable;

    public int $tries = 40;

    public int $timeout = 21900;

    public int $maxExceptions = 1;

    public function __construct(public int $importId)
    {
        $this->onConnection(config('mycpanel.backups.connection'))->onQueue('backups');
    }

    public function handle(AgentClient $agent): void
    {
        $imp = VirtualminImport::find($this->importId);
        if (! $imp || ! $imp->action) {
            return;
        }
        try {
            match ($imp->action) {
                'analyze' => $this->analyze($agent, $imp),
                'preview' => $this->preview($agent, $imp),
                'apply' => $this->apply($agent, $imp),
                'rollback' => $this->rollback($agent, $imp),
            };
        } catch (AgentException $e) {
            // the agent runs one import at a time: wait for the other one
            if ($e->getCode() === 409 && str_contains($e->detail(), 'another import')) {
                $this->release(60);

                return;
            }
            $this->fail($e);
        }
    }

    private function analyze(AgentClient $agent, VirtualminImport $imp): void
    {
        $agent->analyzeImport($imp->agent_id);
        $imp->forceFill(['status' => 'analyzed', 'action' => null, 'error' => null, 'plan' => null])->save();
    }

    private function preview(AgentClient $agent, VirtualminImport $imp): void
    {
        $c = $imp->choices ?? [];
        $res = $agent->applyImport($imp->agent_id, self::agentAccounts($c), $c['domains'] ?? [], true);
        $imp->forceFill(['status' => 'analyzed', 'action' => null, 'error' => null, 'plan' => $res['steps'] ?? []])->save();
    }

    private function apply(AgentClient $agent, VirtualminImport $imp): void
    {
        $c = $imp->choices ?? [];
        $res = $agent->applyImport($imp->agent_id, self::agentAccounts($c), $c['domains'] ?? []);
        $owners = collect($c['accounts'] ?? [])->pluck('owner_id', 'user');
        $created = ['domains' => [], 'databases' => []];
        DB::transaction(function () use ($res, $owners, &$created) {
            foreach ($res['sites'] ?? [] as $s) {
                $d = new Domain(['domain' => $s['domain'], 'owner_id' => $owners[$s['user']] ?? null, 'system_user' => $s['user'],
                    'php_version' => ($s['php'] ?? '') ?: null, 'web_dir' => $s['web_dir'] ?? '']);
                $d->forceFill(['status' => 'active', 'aliases' => ($s['aliases'] ?? null) ?: null])->save();
                if (! empty($s['cert'])) {
                    // its existing certificate, installed like an upload (never renewed here)
                    $d->forceFill(['https' => true, 'cert_method' => 'upload', 'cert_names' => $s['cert']['names'] ?? null,
                        'cert_expires_at' => isset($s['cert']['not_after']) ? Carbon::parse($s['cert']['not_after']) : null])->save();
                }
                $created['domains'][] = $d->id;
            }
            foreach ($res['databases'] ?? [] as $db) {
                $h = HostedDatabase::create(['engine' => $db['engine'], 'name' => $db['name'], 'owner_id' => $owners[$db['owner']] ?? null, 'system_user' => $db['owner']]);
                $created['databases'][] = $h->id;
            }
        });
        $imp->forceFill(['status' => 'applied', 'action' => null, 'error' => null, 'result' => $res, 'created' => $created])->save();
        AuditLogger::record('import.applied', null, [
            'file' => $imp->file, 'import' => $imp->agent_id,
            'sites' => array_column($res['sites'] ?? [], 'domain'),
            'databases' => array_map(fn ($x) => $x['engine'].':'.$x['name'], $res['databases'] ?? []),
        ], actor: $imp->user);
    }

    /** The agent's part of the account choices (the owner is the panel's business). */
    private static function agentAccounts(array $choices): array
    {
        return array_map(fn ($a) => ['virtualmin_user' => $a['virtualmin_user'], 'user' => $a['user']], $choices['accounts'] ?? []);
    }

    private function rollback(AgentClient $agent, VirtualminImport $imp): void
    {
        $agent->rollbackImport($imp->agent_id);
        $c = $imp->created ?? [];
        Domain::whereIn('id', $c['domains'] ?? [])->delete();
        HostedDatabase::whereIn('id', $c['databases'] ?? [])->delete();
        $imp->forceFill(['status' => 'rolled_back', 'action' => null, 'error' => null, 'created' => null])->save();
        AuditLogger::record('import.rolled_back', null, ['file' => $imp->file, 'import' => $imp->agent_id,
            'sites' => array_column($imp->result['sites'] ?? [], 'domain')], actor: $imp->user);
    }

    public function failed(Throwable $e): void
    {
        $imp = VirtualminImport::find($this->importId);
        if (! $imp) {
            return;
        }
        $error = $e instanceof AgentException ? $e->detail() : $e->getMessage();
        $action = $imp->action;
        $status = match ($action) {
            // a refused preview changed nothing; a failed apply was undone
            // by the agent and can be tried again with other choices
            'preview' => 'analyzed',
            'apply' => str_contains($error, 'undoing what was done failed') ? 'rollback_failed' : 'analyzed',
            'rollback' => 'rollback_failed',
            default => 'failed',
        };
        $imp->forceFill(['status' => $status, 'action' => null, 'error' => mb_substr($error, 0, 8000)])->save();
        if (in_array($action, ['apply', 'rollback'], true)) {
            AuditLogger::record('import.'.$action.'_failed', null, ['file' => $imp->file, 'import' => $imp->agent_id, 'error' => mb_substr($error, 0, 255)], actor: $imp->user);
        }
    }
}
