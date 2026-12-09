<?php

namespace App\Http\Controllers;

use App\Actions\Fortify\CreateNewUser;
use Illuminate\Http\JsonResponse;
use Illuminate\Http\Request;
use Illuminate\Support\Facades\Validator;
use Illuminate\Support\Str;

/**
 * Live "is this username free?" hint on the register form. Usernames are
 * shown publicly in the panel anyway; emails are NOT checked here to avoid
 * account enumeration (the register POST already reports duplicates).
 */
class UsernameAvailabilityController extends Controller
{
    public function __invoke(Request $request): JsonResponse
    {
        $username = Str::lower(trim((string) $request->query('username')));
        $validator = Validator::make(['username' => $username], ['username' => CreateNewUser::usernameRules()]);

        return response()->json([
            'available' => ! $validator->fails(),
            'message' => $validator->errors()->first('username') ?: null,
        ]);
    }
}
