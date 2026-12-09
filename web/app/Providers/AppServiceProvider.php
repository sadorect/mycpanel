<?php

namespace App\Providers;

use App\Services\Agent\AgentClient;
use Illuminate\Http\Client\Factory;
use Illuminate\Support\ServiceProvider;

class AppServiceProvider extends ServiceProvider
{
    public function register(): void
    {
        $this->app->singleton(AgentClient::class, fn ($app) => new AgentClient(
            $app->make(Factory::class),
            config('agent.socket'),
            config('agent.timeout'),
        ));
    }

    public function boot(): void
    {
        //
    }
}
