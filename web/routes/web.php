<?php

use App\Http\Controllers\DashboardController;
use Illuminate\Support\Facades\Route;

// TODO: put behind auth once Fortify/RBAC is ported (roadmap step 2).
Route::get('/', DashboardController::class)->name('dashboard');
