<?php

namespace App\Http\Controllers;

use App\Hosting\PlanLimits;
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

        return view('dashboard', ['info' => $info, 'agentError' => $agentError, 'plan' => $plan, 'usage' => $usage]);
    }
}
