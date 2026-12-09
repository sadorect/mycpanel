<?php

namespace App\Console\Commands;

use App\Enums\Role;
use App\Models\User;
use Illuminate\Console\Command;
use Illuminate\Support\Facades\Hash;
use Illuminate\Support\Str;

use function Laravel\Prompts\password;

class MakeAdmin extends Command
{
    protected $signature = 'mycpanel:make-admin {email : Email of the admin} {--name=Administrator} {--username=admin}';

    protected $description = 'Create an admin account, or promote an existing user to admin';

    public function handle(): int
    {
        $email = Str::lower($this->argument('email'));
        $user = User::where('email', $email)->first();

        if ($user) {
            $user->forceFill(['role' => Role::Admin, 'is_active' => true, 'email_verified_at' => $user->email_verified_at ?? now()])->save();
            $this->info("Promoted {$email} to admin.");

            return self::SUCCESS;
        }

        $pw = password('Password for the new admin');
        if (strlen($pw) < 8) {
            $this->error('Password must be at least 8 characters.');

            return self::FAILURE;
        }

        $user = new User(['name' => $this->option('name'), 'username' => Str::lower($this->option('username')), 'email' => $email, 'password' => $pw]);
        $user->forceFill(['role' => Role::Admin, 'is_active' => true, 'email_verified_at' => now()])->save();
        $this->info("Created admin {$email}.");

        return self::SUCCESS;
    }
}
