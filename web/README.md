# web/ — Laravel control plane (not yet scaffolded)

Planned: `composer create-project laravel/laravel web`, then Fortify (auth),
policies (RBAC), Horizon (queues), Reverb (live metrics).

All host changes go through the agent client (`app/Services/AgentClient.php`,
Guzzle with `curl` option `CURLOPT_UNIX_SOCKET_PATH` = `/run/mycpanel/agent.sock`).
Laravel must never shell out or touch system files itself.
