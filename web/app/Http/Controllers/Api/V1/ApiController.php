<?php

namespace App\Http\Controllers\Api\V1;

use App\Enums\DomainStatus;
use App\Http\Controllers\Controller;
use App\Models\Domain;
use App\Services\Agent\AgentException;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;

/**
 * The REST API acts only on the token owner's own sites, as the panel's
 * customer pages do, also for admins: no token can administer the server.
 */
abstract class ApiController extends Controller
{
    /** One of the user's active sites, else 404 (others' sites are not revealed). */
    protected function site(Request $request, string $domain): Domain
    {
        return Domain::where('domain', $domain)->where('owner_id', $request->user()->id)
            ->where('status', DomainStatus::Active)->firstOr(fn () => abort(404, __('No such site.')));
    }

    protected function agentError(AgentException $e): JsonResponse
    {
        if ($e->isPermanent() || in_array($e->getCode(), [422, 500, 502], true)) {
            return response()->json(['message' => $e->detail()], in_array($e->getCode(), [400, 404, 409, 422], true) ? $e->getCode() : 422);
        }
        report($e);

        return response()->json(['message' => __('The host agent is not reachable.')], 503);
    }

    protected static function siteJson(Domain $d): array
    {
        return ['domain' => $d->domain, 'status' => $d->status->value, 'system_user' => $d->system_user, 'php' => $d->php_version,
            'web_dir' => $d->web_dir, 'aliases' => $d->aliases ?? [], 'created_at' => $d->created_at?->toIso8601String()];
    }
}
