<?php

namespace App\Actions\Fortify;

use App\Concerns\PasswordValidationRules;
use App\Concerns\ProfileValidationRules;
use App\Models\User;
use Illuminate\Support\Facades\Validator;
use Illuminate\Support\Str;
use Laravel\Fortify\Contracts\CreatesNewUsers;

class CreateNewUser implements CreatesNewUsers
{
    use PasswordValidationRules, ProfileValidationRules;

    /** @return array<int, mixed> */
    public static function usernameRules(): array
    {
        return ['required', 'string', 'min:3', 'max:32', 'regex:/^[a-z0-9_.-]+$/', 'unique:users,username'];
    }

    /**
     * Validate and create a newly registered user.
     *
     * @param  array<string, string>  $input
     */
    public function create(array $input): User
    {
        $input['username'] = Str::lower(trim((string) ($input['username'] ?? '')));

        Validator::make($input, [
            ...$this->profileRules(),
            'username' => self::usernameRules(),
            'password' => $this->passwordRules(),
        ])->validate();

        // New accounts are admin-less 'user' accounts; email verification is the activation step.
        return User::create([
            'name' => $input['name'],
            'username' => $input['username'],
            'email' => $input['email'],
            'password' => $input['password'],
        ]);
    }
}
