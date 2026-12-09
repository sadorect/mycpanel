<?php

return [
    // Unix socket of the privileged mycpanel-agent (see ../agent).
    'socket' => env('AGENT_SOCKET', '/run/mycpanel/agent.sock'),
    'timeout' => (int) env('AGENT_TIMEOUT', 5),
];
