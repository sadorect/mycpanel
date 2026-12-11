<?php

namespace App\Console\Commands;

use App\Enums\Role;
use App\Models\User;
use Illuminate\Console\Command;
use Illuminate\Support\Facades\Password;
use Illuminate\Support\Facades\URL;
use Illuminate\Support\Str;

use function Laravel\Prompts\password;

class MakeAdmin extends Command
{
    protected $signature = 'mycpanel:make-admin {email : Email of the admin} {--name=Administrator} {--username=admin} {--setup-link : No password now: print a one-time link to set it (for installers and lost access)}';

    protected $description = 'Create an admin account, or promote an existing user to admin';

    public function handle(): int
    {
        $email = Str::lower($this->argument('email'));
        $user = User::where('email', $email)->first();

        if ($user) {
            $user->forceFill(['role' => Role::Admin, 'is_active' => true, 'email_verified_at' => $user->email_verified_at ?? now()])->save();
            $this->info("Promoted {$email} to admin.");

            return $this->option('setup-link') ? $this->printLink($user) : self::SUCCESS;
        }

        if ($this->option('setup-link')) {
            // nobody knows this password: the link sets the real one
            $pw = Str::password(40);
        } else {
            $pw = password('Password for the new admin');
            if (strlen($pw) < 8) {
                $this->error('Password must be at least 8 characters.');

                return self::FAILURE;
            }
        }

        $user = new User(['name' => $this->option('name'), 'username' => Str::lower($this->option('username')), 'email' => $email, 'password' => $pw]);
        $user->forceFill(['role' => Role::Admin, 'is_active' => true, 'email_verified_at' => now()])->save();
        $this->info("Created admin {$email}.");

        return $this->option('setup-link') ? $this->printLink($user) : self::SUCCESS;
    }

    /** A password-reset link: one use, valid for auth.passwords.users.expire minutes. */
    private function printLink(User $user): int
    {
        $token = Password::broker()->createToken($user);
        // the panel's address, not the CLI's
        URL::forceRootUrl(config('app.url'));
        URL::forceScheme(parse_url((string) config('app.url'), PHP_URL_SCHEME) ?: 'https');
        $minutes = (int) config('auth.passwords.users.expire', 60);
        $this->line('Set the password within '.$minutes.' minutes at:');
        $this->line(route('password.reset', ['token' => $token, 'email' => $user->email]));

        return self::SUCCESS;
    }
}
