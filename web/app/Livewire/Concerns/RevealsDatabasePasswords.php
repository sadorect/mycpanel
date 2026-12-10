<?php

namespace App\Livewire\Concerns;

use App\Audit\AuditLogger;
use App\Models\HostedDatabase;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;

/**
 * Shared by the admin page and "My sites": shows a database password once.
 * Resetting requires a recently confirmed account password, so a stolen
 * session cannot quietly obtain database credentials.
 */
trait RevealsDatabasePasswords
{
    /** @var array{name: string, engine: string, password: string}|null */
    public ?array $revealed = null;

    public ?string $passwordError = null;

    protected function passwordRecentlyConfirmed(): bool
    {
        $at = (int) session('auth.password_confirmed_at', 0);

        return $at > 0 && time() - $at < (int) config('auth.password_timeout', 10800);
    }

    protected function resetPasswordFor(HostedDatabase $db, string $returnTo): mixed
    {
        if (! $this->passwordRecentlyConfirmed()) {
            session()->put('url.intended', $returnTo);

            return $this->redirectRoute('password.confirm');
        }
        $this->passwordError = null;
        try {
            $res = app(AgentClient::class)->resetDatabasePassword($db->engine, $db->name);
        } catch (AgentException $e) {
            report($e);
            $this->passwordError = $e->isPermanent() || $e->getCode() === 502 ? $e->detail() : __('The host agent is not reachable.');
            Flux::toast(variant: 'danger', text: __('Password not changed: :e', ['e' => $this->passwordError]));

            return null;
        }
        AuditLogger::record('database.password_reset', $db->owner, ['engine' => $db->engine, 'name' => $db->name]);
        $this->reveal($db, $res['password']);

        return null;
    }

    protected function reveal(HostedDatabase $db, string $password): void
    {
        $this->revealed = ['name' => $db->name, 'engine' => $db->engine, 'password' => $password];
        Flux::modal('db-password')->show();
    }

    /** Drop the password from the component state as soon as it has been seen. */
    public function forgetPassword(): void
    {
        $this->revealed = null;
        Flux::modal('db-password')->close();
    }
}
