<?php

namespace App\Http\Controllers\Api\V1;

use App\Hosting\Deploys;
use App\Models\Deployment;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;

class DeployController extends ApiController
{
    /** Queues a deploy of the branch's newest commit; poll GET .../deployments. */
    public function store(Request $request, Deploys $deploys, string $domain): JsonResponse
    {
        $site = $this->site($request, $domain);
        abort_unless($site->deploy()->exists(), 422, __('The site is not set up for Git deploys.'));
        $run = $deploys->queue($site, 'api', $request->user());

        return response()->json(self::json($run), 202);
    }

    public function index(Request $request, string $domain): JsonResponse
    {
        $site = $this->site($request, $domain);

        return response()->json(['deployments' => Deployment::where('domain_id', $site->id)->latest('id')->limit(20)->get()
            ->map(fn (Deployment $d) => self::json($d))->all()]);
    }

    public static function json(Deployment $d): array
    {
        return ['id' => $d->id, 'status' => $d->status, 'trigger' => $d->trigger, 'branch' => $d->branch, 'commit' => $d->commit,
            'message' => $d->message, 'release' => $d->release, 'rolled_back' => $d->rolled_back, 'error' => $d->error,
            'created_at' => $d->created_at?->toIso8601String(), 'finished_at' => $d->finished_at?->toIso8601String()];
    }
}
