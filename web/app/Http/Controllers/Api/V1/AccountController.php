<?php

namespace App\Http\Controllers\Api\V1;

use App\Hosting\PlanLimits;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;

class AccountController extends ApiController
{
    public function me(Request $request, PlanLimits $limits): JsonResponse
    {
        $u = $request->user();
        $plan = $u->plan;

        return response()->json([
            'id' => $u->id, 'name' => $u->name, 'username' => $u->username, 'email' => $u->email,
            'token' => ['name' => $u->currentAccessToken()->name, 'abilities' => $u->currentAccessToken()->abilities,
                'expires_at' => $u->currentAccessToken()->expires_at?->toIso8601String()],
            'plan' => $plan ? ['name' => $plan->name, 'usage' => $limits->usage($u)] : null,
        ]);
    }

    public function sites(Request $request): JsonResponse
    {
        return response()->json(['sites' => Domain::where('owner_id', $request->user()->id)->orderBy('domain')->get()->map(fn ($d) => self::siteJson($d))]);
    }

    public function show(Request $request, string $domain): JsonResponse
    {
        return response()->json(self::siteJson($this->site($request, $domain)));
    }

    public function stats(Request $request, AgentClient $agent, string $domain): JsonResponse
    {
        $site = $this->site($request, $domain);
        $days = (int) $request->query('days', 30);
        try {
            return response()->json($agent->siteStats($site->domain, max(1, min(90, $days))));
        } catch (AgentException $e) {
            return $this->agentError($e);
        }
    }

    public function logs(Request $request, AgentClient $agent, string $domain): JsonResponse
    {
        $site = $this->site($request, $domain);
        $v = $request->validate(['file' => ['required', 'in:access,error,php-error,php-slow'], 'lines' => ['integer', 'min:1', 'max:2000'], 'grep' => ['nullable', 'string', 'max:200']]);
        try {
            return response()->json($agent->siteLog($site->domain, $v['file'], (int) ($v['lines'] ?? 200), (string) ($v['grep'] ?? '')));
        } catch (AgentException $e) {
            return $this->agentError($e);
        }
    }

    public function databases(Request $request): JsonResponse
    {
        return response()->json(['databases' => HostedDatabase::where('owner_id', $request->user()->id)->orderBy('name')->get()
            ->map(fn ($db) => ['engine' => $db->engine, 'name' => $db->name, 'system_user' => $db->system_user, 'status' => $db->status->value,
                'created_at' => $db->created_at?->toIso8601String()])]);
    }
}
