<?php

namespace App\Http\Controllers;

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

        return view('dashboard', ['info' => $info, 'agentError' => $agentError]);
    }
}
