<?php

namespace App\Http\Controllers\Api\V1;

use App\Audit\AuditLogger;
use App\Hosting\PlanLimits;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;

class MailboxController extends ApiController
{
    public function index(Request $request, AgentClient $agent, string $domain): JsonResponse
    {
        $site = $this->site($request, $domain);
        try {
            $view = $agent->mailDomain($site->domain);
        } catch (AgentException $e) {
            return $this->agentError($e);
        }

        return response()->json(['mailboxes' => array_map(fn ($m) => ['address' => $m['address'], 'quota_mb' => $m['quota_mb'], 'used_bytes' => $m['used_bytes'] ?? 0],
            $view['mailboxes'] ?? [])]);
    }

    /** The new mailbox's password is in the answer, once. */
    public function store(Request $request, AgentClient $agent, PlanLimits $limits, string $domain): JsonResponse
    {
        $site = $this->site($request, $domain);
        $v = $request->validate([
            'local' => ['required', 'string', 'max:64', 'regex:/^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$/', 'not_regex:/\.\./'],
            'quota_mb' => ['integer', 'min:0', 'max:1048576'],
        ]);
        $quota = (int) ($v['quota_mb'] ?? 0);
        try {
            if ($why = PlanLimits::mailboxQuotaRefusal($site->owner, $quota) ?? $limits->refusal($site->owner, 'mailboxes')) {
                return response()->json(['message' => $why], 422);
            }
            $res = $agent->createMailbox($site->domain, $v['local'], $quota);
        } catch (AgentException $e) {
            return $this->agentError($e);
        }
        $address = $v['local'].'@'.$site->domain;
        AuditLogger::record('mail.mailbox_created', $site->owner, ['address' => $address, 'quota_mb' => $quota]);

        return response()->json(['address' => $address, 'quota_mb' => $quota, 'password' => $res['password'] ?? null], 201);
    }

    public function destroy(Request $request, AgentClient $agent, string $domain, string $local): JsonResponse
    {
        $site = $this->site($request, $domain);
        abort_unless(preg_match('/^[a-z0-9._-]{1,64}$/', $local) === 1, 404);
        try {
            $agent->deleteMailbox($site->domain, $local);
        } catch (AgentException $e) {
            return $this->agentError($e);
        }
        AuditLogger::record('mail.mailbox_deleted', $site->owner, ['address' => $local.'@'.$site->domain]);

        return response()->json(null, 204);
    }
}
