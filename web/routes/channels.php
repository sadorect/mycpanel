<?php

use Illuminate\Support\Facades\Broadcast;

Broadcast::channel('App.Models.User.{id}', function ($user, $id) {
    return (string) $user->id === (string) $id;
});

// Live monitoring samples (App\Events\MonitoringSnapshot): admins only.
Broadcast::channel('monitoring', fn ($user) => $user->isAdmin() && $user->is_active);
