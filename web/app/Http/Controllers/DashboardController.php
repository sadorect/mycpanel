<?php

namespace App\Http\Controllers;

use App\Hosting\PlanLimits;
use App\Models\Alert;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Models\User;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Http\Request;

class DashboardController extends Controller
{
    public function __invoke(Request $request, AgentClient $agent)
    {
        $info = null;
        $agentError = null;

        // Host details are admin-only; regular users never trigger an agent call.
        if ($request->user()->isAdmin()) {
            try {
                $info = $agent->systemInfo();
            } catch (AgentException $e) {
                report($e);
                $agentError = __('The host agent is not reachable.');
            }
        }

        // a customer sees what their plan allows and how much is in use
        $plan = $request->user()->plan;
        $usage = $plan ? cache()->remember('plan-usage:'.$request->user()->id, 60, fn () => app(PlanLimits::class)->usage($request->user())) : [];

        $user = $request->user();
        // the counts on the dashboard's tiles: the whole server for admins, their own for others
        $counts = $user->isAdmin()
            ? [
                'sites' => Domain::count(),
                'databases' => HostedDatabase::count(),
                'users' => User::count(),
                'alerts' => Alert::open()->count(),
                'critical' => Alert::open()->where('severity', 'critical')->exists(),
            ]
            : [
                'sites' => Domain::where('owner_id', $user->id)->count(),
                'databases' => HostedDatabase::where('owner_id', $user->id)->count(),
            ];
        $sites = Domain::where('owner_id', $user->id)->orderBy('domain')->limit(6)->get();

        return view('dashboard', ['info' => $info, 'agentError' => $agentError, 'plan' => $plan, 'usage' => $usage, 'counts' => $counts, 'sites' => $sites]);
    }
}
