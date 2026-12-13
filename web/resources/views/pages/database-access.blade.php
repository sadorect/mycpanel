<?php

use App\Audit\AuditLogger;
use App\Enums\DatabaseStatus;
use App\Models\HostedDatabase;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

/**
 * Extra logins and remote access for one database. Admins and the
 * database's owner may use it; showing or setting a password needs a
 * recently confirmed account password.
 */
new #[Title('Database access')] class extends Component {
    public HostedDatabase $database;

    public string $suffix = '';
    public bool $readOnly = true;
    public ?array $loginPreview = null;

    /** login name => newline-separated addresses being edited */
    public array $hostsText = [];
    public ?string $hostsLogin = null;
    public ?array $hostsPreview = null;

    /** @var array{name: string, password: string}|null shown once */
    public ?array $revealed = null;
    public ?string $error = null;

    public function mount(HostedDatabase $database): void
    {
        abort_unless(Auth::user()->isAdmin() || $database->owner_id === Auth::id(), 403);
        abort_unless($database->status === DatabaseStatus::Active, 404);
        $this->database = $database;
    }

    private function agent(): AgentClient
    {
        return app(AgentClient::class);
    }

    private function confirmed(): bool
    {
        $at = (int) session('auth.password_confirmed_at', 0);

        return $at > 0 && time() - $at < (int) config('auth.password_timeout', 10800);
    }

    private function needConfirmation(): mixed
    {
        session()->put('url.intended', route('databases.access', $this->database));

        return $this->redirectRoute('password.confirm');
    }

    private function fail(AgentException $e): void
    {
        report($e);
        $this->error = $e->isPermanent() || $e->getCode() === 502 ? $e->detail() : __('The host agent is not reachable.');
    }

    private function loginName(): string
    {
        return $this->database->system_user.'_'.strtolower(trim($this->suffix));
    }

    public function updated($property): void
    {
        if (in_array($property, ['suffix', 'readOnly'], true)) {
            $this->loginPreview = null;
        }
        if (str_starts_with($property, 'hostsText')) {
            $this->hostsPreview = null;
        }
    }

    public function previewLogin(): void
    {
        $this->validate(['suffix' => ['required', 'regex:/^[a-z0-9]+(_[a-z0-9]+)*$/', 'max:24']], [
            'suffix.regex' => __('Lowercase letters and digits, words separated by single underscores.'),
        ]);
        $this->reset('loginPreview', 'error');
        try {
            $this->loginPreview = $this->agent()->createDatabaseLogin($this->database->engine, $this->database->name, $this->loginName(), $this->readOnly, dryRun: true);
        } catch (AgentException $e) {
            $this->fail($e);
        }
    }

    public function createLogin(): mixed
    {
        abort_unless($this->loginPreview !== null, 422);
        if (! $this->confirmed()) {
            return $this->needConfirmation();
        }
        try {
            $res = $this->agent()->createDatabaseLogin($this->database->engine, $this->database->name, $this->loginName(), $this->readOnly);
        } catch (AgentException $e) {
            $this->fail($e);

            return null;
        }
        AuditLogger::record('database.login_created', $this->database->owner, ['database' => $this->database->name, 'login' => $this->loginName(), 'read_only' => $this->readOnly]);
        if (! empty($res['password'])) {
            $this->reveal($this->loginName(), $res['password']);
        }
        $this->reset('suffix', 'loginPreview');

        return null;
    }

    public function deleteLogin(string $login): void
    {
        $this->error = null;
        try {
            $this->agent()->deleteDatabaseLogin($this->database->engine, $this->database->name, $login);
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        AuditLogger::record('database.login_deleted', $this->database->owner, ['database' => $this->database->name, 'login' => $login]);
        Flux::toast(variant: 'success', text: __('Login :l deleted.', ['l' => $login]));
    }

    public function resetPassword(string $login): mixed
    {
        if (! $this->confirmed()) {
            return $this->needConfirmation();
        }
        $this->error = null;
        try {
            $res = $this->agent()->resetDatabasePassword($this->database->engine, $this->database->name, $login);
        } catch (AgentException $e) {
            $this->fail($e);

            return null;
        }
        AuditLogger::record('database.password_reset', $this->database->owner, ['engine' => $this->database->engine, 'name' => $this->database->name, 'login' => $login]);
        $this->reveal($login, $res['password']);

        return null;
    }

    private function hostsFor(string $login): array
    {
        return array_values(array_filter(array_map('trim', preg_split('/[\s,]+/', $this->hostsText[$login] ?? ''))));
    }

    public function previewHosts(string $login): void
    {
        $this->reset('hostsPreview', 'error');
        $this->hostsLogin = $login;
        try {
            $this->hostsPreview = $this->agent()->setDatabaseHosts($this->database->engine, $this->database->name, $login, $this->hostsFor($login), dryRun: true);
        } catch (AgentException $e) {
            $this->fail($e);
        }
    }

    public function applyHosts(): mixed
    {
        abort_unless($this->hostsLogin && $this->hostsPreview, 422);
        if ($this->database->engine === 'mysql' && ! $this->confirmed()) {
            return $this->needConfirmation(); // a new password will be shown
        }
        $login = $this->hostsLogin;
        try {
            $res = $this->agent()->setDatabaseHosts($this->database->engine, $this->database->name, $login, $this->hostsFor($login));
        } catch (AgentException $e) {
            $this->fail($e);

            return null;
        }
        AuditLogger::record('database.remote_hosts_set', $this->database->owner, ['database' => $this->database->name, 'login' => $login, 'hosts' => $this->hostsFor($login)]);
        $this->reset('hostsLogin', 'hostsPreview');
        if (! empty($res['password'])) {
            $this->reveal($login, $res['password']);
        } else {
            Flux::toast(variant: 'success', text: __('Remote access updated.'));
        }

        return null;
    }

    private function reveal(string $login, string $password): void
    {
        $this->revealed = ['name' => $login, 'password' => $password];
        Flux::modal('login-password')->show();
    }

    public function forgetPassword(): void
    {
        $this->revealed = null;
        Flux::modal('login-password')->close();
    }

    public function with(): array
    {
        $record = null;
        $agentError = null;
        try {
            $record = collect($this->agent()->databases())->first(fn ($d) => $d['engine'] === $this->database->engine && $d['name'] === $this->database->name);
        } catch (AgentException $e) {
            report($e);
            $agentError = __('The host agent is not reachable.');
        }
        $logins = [['name' => $this->database->name, 'read_only' => false, 'main' => true, 'remote_hosts' => $record['remote_hosts'] ?? []]];
        foreach ($record['logins'] ?? [] as $l) {
            $logins[] = $l + ['main' => false, 'remote_hosts' => []];
        }
        foreach ($logins as $l) {
            $this->hostsText[$l['name']] ??= implode("\n", $l['remote_hosts'] ?? []);
        }

        return ['logins' => $logins, 'agentError' => $agentError, 'c' => $this->database->connection()];
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4">
    <div>
        <x-page-header icon="circle-stack" :title="__('Access to :db', ['db' => $database->name])" />
        <flux:text>{{ $database->engineLabel() }} · {{ __('port :p', ['p' => $c['port']]) }}</flux:text>
    </div>

    @if ($agentError)
        <flux:callout variant="warning" icon="exclamation-triangle">{{ $agentError }}</flux:callout>
    @endif
    @if ($error)
        <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $error }}</pre></flux:callout>
    @endif

    @foreach ($logins as $l)
        <div class="space-y-3 rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="db-login">
            <div class="flex items-center justify-between">
                <div class="font-mono font-medium">{{ $l['name'] }}
                    <flux:badge size="sm" :color="$l['read_only'] ? 'sky' : 'zinc'">{{ $l['main'] ? __('main login') : ($l['read_only'] ? __('read-only') : __('full access')) }}</flux:badge>
                </div>
                <div class="flex gap-2">
                    <flux:button size="sm" wire:click="resetPassword('{{ $l['name'] }}')">{{ __('Reset password') }}</flux:button>
                    @unless ($l['main'])
                        <flux:button size="sm" variant="danger" wire:click="deleteLogin('{{ $l['name'] }}')" wire:confirm="{{ __('Delete login :l? Anything it created stays, owned by :db.', ['l' => $l['name'], 'db' => $database->name]) }}">{{ __('Delete') }}</flux:button>
                    @endunless
                </div>
            </div>
            <div>
                <flux:textarea rows="2" wire:model.live.debounce.500ms="hostsText.{{ $l['name'] }}" class="font-mono"
                    :label="__('Remote access from (IP addresses or IPv4 networks, one per line; empty = this server only)')" placeholder="203.0.113.7&#10;198.51.100.0/24" />
                <div class="mt-2 flex items-center gap-2">
                    <flux:button size="sm" wire:click="previewHosts('{{ $l['name'] }}')">{{ __('Preview') }}</flux:button>
                    @if ($database->engine === 'mysql')
                        <flux:text size="sm">{{ __('On MySQL, changing remote access sets a new password for this login.') }}</flux:text>
                    @endif
                </div>
                @if ($hostsPreview && $hostsLogin === $l['name'])
                    <div class="mt-2 space-y-1 text-sm" data-test="hosts-preview">
                        @forelse ($hostsPreview['steps'] ?? [] as $step)
                            <div>• {{ $step }}</div>
                        @empty
                            <div>{{ __('Nothing to change.') }}</div>
                        @endforelse
                        @foreach ($hostsPreview['notes'] ?? [] as $note)
                            <flux:text class="text-amber-600">{{ $note }}</flux:text>
                        @endforeach
                        @if (! empty($hostsPreview['steps']))
                            <flux:button size="sm" variant="primary" wire:click="applyHosts">{{ __('Apply') }}</flux:button>
                        @endif
                    </div>
                @endif
            </div>
        </div>
    @endforeach

    <form wire:submit="previewLogin" class="space-y-3 rounded-xl border border-dashed border-neutral-300 p-4 dark:border-neutral-600">
        <flux:heading size="lg">{{ __('Add a login') }}</flux:heading>
        <flux:input.group :label="__('Login name')">
            <flux:input.group.prefix>{{ $database->system_user }}_</flux:input.group.prefix>
            <flux:input wire:model.live.debounce.400ms="suffix" placeholder="report" />
        </flux:input.group>
        <flux:error name="suffix" />
        <flux:radio.group wire:model.live="readOnly" :label="__('Access')">
            <flux:radio :value="true" :label="__('Read-only (reporting, backups, analytics)')" />
            <flux:radio :value="false" :label="__('Full access, like the main login')" />
        </flux:radio.group>
        @if ($loginPreview)
            <div class="text-sm" data-test="login-preview">
                @foreach ($loginPreview['steps'] ?? [] as $step)
                    <div>• {{ $step }}</div>
                @endforeach
            </div>
        @endif
        <div class="flex gap-2">
            <flux:button type="submit">{{ __('Preview') }}</flux:button>
            @if ($loginPreview && ($loginPreview['status'] ?? '') !== 'unchanged')
                <flux:button variant="primary" wire:click="createLogin">{{ __('Create login') }}</flux:button>
            @endif
        </div>
    </form>

    <flux:modal name="login-password" class="max-w-lg" :dismissible="false" :closable="false">
        @if ($revealed)
            <div class="space-y-4" data-test="login-password">
                <flux:heading size="lg">{{ __('Password for :name', ['name' => $revealed['name']]) }}</flux:heading>
                <flux:callout variant="warning" icon="key">{{ __('Copy it now. It is not stored anywhere and cannot be shown again; you can only reset it.') }}</flux:callout>
                <flux:input :value="$revealed['password']" readonly copyable class="font-mono" :label="__('Password')" />
                <div class="flex justify-end"><flux:button variant="primary" wire:click="forgetPassword">{{ __('I have saved it') }}</flux:button></div>
            </div>
        @endif
    </flux:modal>
</div>
