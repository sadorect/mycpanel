<?php

namespace App\Http\Controllers;

use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;

class DashboardController extends Controller
{
    public function __invoke(AgentClient $agent)
    {
        try {
            $info = $agent->systemInfo();
            $error = null;
        } catch (AgentException $e) {
            report($e);
            $info = null;
            $error = 'The host agent is not reachable.';
        }

        return view('dashboard', ['info' => $info, 'error' => $error]);
    }
}
