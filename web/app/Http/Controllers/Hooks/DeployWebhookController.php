<?php

namespace App\Http\Controllers\Hooks;

use App\Enums\DomainStatus;
use App\Hosting\Deploys;
use App\Http\Controllers\Controller;
use App\Models\SiteDeploy;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;

/**
 * Push webhooks from GitHub, Gitea/Forgejo (HMAC-SHA256 of the body with
 * the site's secret) and GitLab (the secret as a token). A push to the
 * deployed branch queues a deploy when automatic deploys are on.
 */
class DeployWebhookController extends Controller
{
    public function __invoke(Request $request, Deploys $deploys, string $hookId): JsonResponse
    {
        $config = SiteDeploy::with('domain.owner')->where('hook_id', $hookId)->first();
        if (! $config || ! $this->verified($request, $config->webhook_secret)) {
            // the same answer for an unknown address and a bad signature
            return response()->json(['message' => 'Invalid signature.'], 403);
        }
        $event = $request->header('X-GitHub-Event') ?? $request->header('X-Gitea-Event') ?? $request->header('X-Gitlab-Event') ?? '';
        if ($event === 'ping') {
            return response()->json(['message' => 'pong']);
        }
        $ref = $request->json('ref');
        if (! is_string($ref)) {
            return response()->json(['message' => 'Not a push: ignored.'], 202);
        }
        if ($ref !== 'refs/heads/'.$config->branch) {
            return response()->json(['message' => "Not the deployed branch ({$config->branch}): ignored."], 202);
        }
        if ($request->json('deleted') === true) {
            return response()->json(['message' => 'The branch was deleted: ignored.'], 202);
        }
        if (! $config->auto_deploy) {
            return response()->json(['message' => 'Automatic deploys are off for this site.'], 202);
        }
        $domain = $config->domain;
        if ($domain->status !== DomainStatus::Active) {
            return response()->json(['message' => 'The site is not active.'], 409);
        }
        $after = $request->json('after');
        $run = $deploys->queue($domain, 'webhook', meta: is_string($after) && preg_match('/^[0-9a-f]{40}$/', $after) ? ['pushed' => $after] : []);

        return response()->json(['message' => 'Deploy queued.', 'deployment' => $run->id], 202);
    }

    private function verified(Request $request, string $secret): bool
    {
        $body = $request->getContent();
        $mac = hash_hmac('sha256', $body, $secret);
        if ($sig = $request->header('X-Hub-Signature-256')) {
            return hash_equals('sha256='.$mac, $sig);
        }
        foreach (['X-Gitea-Signature', 'X-Forgejo-Signature', 'X-Gogs-Signature'] as $h) {
            if ($sig = $request->header($h)) {
                return hash_equals($mac, $sig);
            }
        }
        if ($token = $request->header('X-Gitlab-Token')) {
            return hash_equals($secret, $token);
        }

        return false;
    }
}
