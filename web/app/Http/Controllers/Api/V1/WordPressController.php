<?php

namespace App\Http\Controllers\Api\V1;

use App\Audit\AuditLogger;
use App\Hosting\PlanLimits;
use App\Jobs\InstallWordPress;
use App\Models\WordPressInstall;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;

class WordPressController extends ApiController
{
    /** Starts an install; poll GET /wordpress/{id}. */
    public function store(Request $request, PlanLimits $limits, string $domain): JsonResponse
    {
        $site = $this->site($request, $domain);
        abort_if($site->php_version === null, 422, __('The site does not run PHP.'));
        abort_if($site->deploy()->exists(), 422, __('The site is published from Git: its files come from the repository.'));
        $v = $request->validate([
            'title' => ['required', 'string', 'max:100', 'not_regex:/[\x00-\x1f\x7f]/'],
            'admin' => ['required', 'string', 'max:60', 'regex:/^[A-Za-z0-9._@-]+$/'],
            'email' => ['required', 'email', 'max:255'],
        ]);
        if (WordPressInstall::where('domain_id', $site->id)->whereIn('status', ['pending', 'running'])->exists()) {
            return response()->json(['message' => __('WordPress is already being installed there.')], 409);
        }
        if ($why = $limits->refusal($site->owner, 'databases')) {
            return response()->json(['message' => $why], 422);
        }
        $install = WordPressInstall::create(['domain_id' => $site->id, 'owner_id' => $site->owner_id, 'requested_by' => $request->user()->id] + $v);
        AuditLogger::record('wordpress.install_requested', $site->owner, ['domain' => $site->domain, 'admin' => $v['admin']]);
        InstallWordPress::dispatch($install->id);

        return response()->json($this->json($install), 202);
    }

    /** The admin password is in the first answer after the install is done, and never again. */
    public function show(Request $request, int $id): JsonResponse
    {
        $install = WordPressInstall::where('owner_id', $request->user()->id)->findOrFail($id);
        $out = $this->json($install);
        if ($install->status === 'done' && $install->password !== null && $request->user()->tokenCan('write')) {
            $out['admin_password'] = $install->password;
            $install->forceFill(['password' => null])->save();
            AuditLogger::record('wordpress.password_shown', $install->owner, ['domain' => $install->domain?->domain]);
        }

        return response()->json($out);
    }

    private function json(WordPressInstall $i): array
    {
        return ['id' => $i->id, 'domain' => $i->domain?->domain, 'status' => $i->status, 'title' => $i->title, 'admin' => $i->admin,
            'database' => $i->database, 'url' => $i->url, 'version' => $i->version, 'error' => $i->error];
    }
}
