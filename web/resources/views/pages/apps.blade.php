<?php

use App\Hosting\PlanLimits;
use App\Audit\AuditLogger;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Attributes\Url;
use Livewire\Component;

/**
 * Long-running processes of a site: Laravel queue workers, Horizon, Reverb
 * and Octane, or an app in any language that serves HTTP itself (Go,
 * Rust, Node…). The agent runs each as a systemd service of the site's
 * account and passes a path of the site (or all of it) to apps that serve.
 */
new #[Title('Apps')] class extends Component {
    public const KINDS = [
        'custom' => 'Your own app (Go, Rust, Node…)',
        'laravel-queue' => 'Laravel queue worker',
        'laravel-horizon' => 'Laravel Horizon',
        'laravel-reverb' => 'Laravel Reverb (WebSockets)',
        'laravel-octane' => 'Laravel Octane',
    ];

    #[Url]
    public string $site = '';

    public ?string $editing = null; // '' = new app, else its name
    public string $name = '';
    public string $kind = 'custom';
    public string $command = '';
    public string $dir = 'public_html';
    public string $path = '';
    public string $envText = '';
    public ?int $memoryMb = null;
    public bool $enabled = true;
    public ?string $error = null;

    public ?string $deleting = null;
    public ?string $logsFor = null;
    public array $logLines = [];

    /** @return list<string> */
    public function sites(): array
    {
        $q = Domain::query();
        if (! Auth::user()->isAdmin()) {
            $q->where('owner_id', Auth::id());
        }

        return $q->orderBy('domain')->pluck('domain')->all();
    }

    public function mount(): void
    {
        $sites = $this->sites();
        if (! in_array($this->site, $sites, true)) {
            $this->site = $sites[0] ?? '';
        }
    }

    private function authorizeSite(): void
    {
        abort_unless($this->site !== '' && in_array($this->site, $this->sites(), true), 403);
    }

    private function agent(): AgentClient
    {
        return app(AgentClient::class);
    }

    private function fail(AgentException $e): void
    {
        if (! $e->isPermanent()) {
            report($e);
        }
        $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
    }

    private function audit(string $event, array $meta): void
    {
        $owner = Domain::where('domain', $this->site)->first()?->owner;
        AuditLogger::record($event, $owner, ['domain' => $this->site] + $meta);
    }

    private function find(string $name): ?array
    {
        return collect($this->agent()->apps($this->site))->firstWhere('name', $name);
    }

    public function edit(string $name = ''): void
    {
        $this->authorizeSite();
        $this->resetErrorBag();
        $this->error = null;
        $app = $name === '' ? null : $this->find($name);
        $this->editing = $name;
        $this->name = $app['name'] ?? '';
        $this->kind = $app['kind'] ?? 'custom';
        $this->command = $app['command'] ?? '';
        $this->dir = $app['dir'] ?? 'public_html';
        $this->path = $app['path'] ?? '';
        $this->envText = collect($app['env'] ?? [])->map(fn ($v, $k) => $k.'='.$v)->implode("\n");
        $this->memoryMb = ($app['memory_mb'] ?? 0) ?: null;
        $this->enabled = $app['enabled'] ?? true;
        Flux::modal('app')->show();
    }

    /** New apps get the path their kind usually serves. */
    public function updatedKind(): void
    {
        if ($this->editing === '') {
            $this->path = match ($this->kind) {
                'laravel-reverb' => '/app',
                'laravel-octane' => '/',
                default => '',
            };
        }
    }

    /** @return array<string, string> */
    private function parseEnv(): array
    {
        $env = [];
        foreach (preg_split('/\R/', $this->envText) as $i => $line) {
            $line = trim($line);
            if ($line === '' || str_starts_with($line, '#')) {
                continue;
            }
            if (! preg_match('/^([A-Za-z_][A-Za-z0-9_]{0,63})=(.*)$/', $line, $m)) {
                $this->addError('envText', __('Line :n is not NAME=value.', ['n' => $i + 1]));

                return [];
            }
            $env[$m[1]] = $m[2];
        }

        return $env;
    }

    public function save(): void
    {
        $this->authorizeSite();
        $this->error = null;
        $this->validate([
            'name' => ['required', 'regex:/^[a-z]([a-z0-9-]{0,30}[a-z0-9])?$/'],
            'kind' => ['required', 'in:'.implode(',', array_keys(self::KINDS))],
            'command' => [$this->kind === 'custom' ? 'required' : 'nullable', 'string', 'max:2000', 'not_regex:/[\r\n]/'],
            'dir' => ['nullable', 'string', 'max:200', 'regex:/^[A-Za-z0-9._\/@+-]*$/'],
            'path' => ['nullable', 'string', 'max:100'],
            'memoryMb' => ['nullable', 'integer', 'min:32', 'max:1048576'],
            'envText' => ['nullable', 'string', 'max:50000'],
        ], ['name.regex' => __('Lowercase letters, digits and dashes, starting with a letter.')]);
        $env = $this->parseEnv();
        if ($this->getErrorBag()->isNotEmpty()) {
            return;
        }
        if ($this->editing !== '' && $this->name !== $this->editing) {
            $this->addError('name', __('An app cannot be renamed.'));

            return;
        }
        if ($this->editing === '') {
            try {
                $this->error = app(PlanLimits::class)->refusal(Domain::where('domain', $this->site)->first()?->owner, 'apps');
            } catch (AgentException $e) {
                $this->fail($e);
            }
            if ($this->error) {
                Flux::modal('app')->close();

                return;
            }
        }
        $spec = ['domain' => $this->site, 'name' => $this->name, 'kind' => $this->kind, 'command' => $this->command,
            'dir' => $this->dir, 'path' => $this->path, 'env' => $env, 'memory_mb' => (int) $this->memoryMb, 'enabled' => $this->enabled];
        try {
            $res = $this->agent()->setApp($spec);
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        $this->audit($this->editing === '' ? 'app.created' : 'app.updated', ['name' => $this->name, 'kind' => $this->kind,
            'path' => $this->path, 'env_names' => array_keys($env)]);
        Flux::modal('app')->close();
        $this->editing = null;
        $port = $res['app']['port'] ?? 0;
        Flux::toast(variant: 'success', text: match ($res['status'] ?? '') {
            'created' => $port ? __('The app :n is running on port :p.', ['n' => $this->name, 'p' => $port]) : __('The app :n is running.', ['n' => $this->name]),
            'unchanged' => __('Nothing changed.'),
            default => __('The app :n was updated.', ['n' => $this->name]),
        });
    }

    public function action(string $name, string $action): void
    {
        $this->authorizeSite();
        abort_unless(in_array($action, ['start', 'stop', 'restart'], true), 400);
        $this->error = null;
        try {
            $this->agent()->appAction($this->site, $name, $action);
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        $this->audit('app.'.$action, ['name' => $name]);
        Flux::toast(variant: 'success', text: match ($action) {
            'start' => __(':n started.', ['n' => $name]),
            'stop' => __(':n stopped.', ['n' => $name]),
            default => __(':n restarted.', ['n' => $name]),
        });
    }

    public function confirmDelete(string $name): void
    {
        $this->authorizeSite();
        $this->deleting = $name;
        $this->error = null;
        Flux::modal('delete-app')->show();
    }

    public function delete(): void
    {
        $this->authorizeSite();
        $name = (string) $this->deleting;
        try {
            $this->agent()->deleteApp($this->site, $name);
        } catch (AgentException $e) {
            $this->fail($e);

            return;
        }
        $this->audit('app.deleted', ['name' => $name]);
        Flux::modal('delete-app')->close();
        $this->deleting = null;
        Flux::toast(variant: 'success', text: __('The app :n was removed.', ['n' => $name]));
    }

    public function showLogs(string $name): void
    {
        $this->authorizeSite();
        $this->logsFor = $name;
        $this->refreshLogs();
        Flux::modal('app-logs')->show();
    }

    public function refreshLogs(): void
    {
        $this->authorizeSite();
        try {
            $this->logLines = $this->agent()->appLogs($this->site, (string) $this->logsFor, 300);
        } catch (AgentException $e) {
            $this->logLines = [$e->isPermanent() ? $e->detail() : __('The host agent is not reachable.')];
        }
    }

    public function with(): array
    {
        $apps = [];
        $agentError = null;
        if ($this->site !== '') {
            $this->authorizeSite();
            try {
                $apps = $this->agent()->apps($this->site);
            } catch (AgentException $e) {
                if ($e->getCode() !== 503) {
                    report($e);
                }
                $agentError = $e->getCode() === 503 ? __('Apps are not enabled on the agent (start it with --apps).') : __('The host agent is not reachable.');
            }
        }

        return ['apps' => $apps, 'siteList' => $this->sites(), 'agentError' => $agentError,
            'php' => Domain::where('domain', $this->site)->value('php_version')];
    }

    /** @return array{0: string, 1: string} label and badge colour */
    public static function state(array $a): array
    {
        $st = $a['status'] ?? null;
        if (! $a['enabled']) {
            return [__('Stopped'), 'zinc'];
        }
        if ($st === null) {
            return [__('Unknown'), 'zinc'];
        }

        return match (true) {
            $st['state'] === 'failed' => [__('Failed'), 'red'],
            $st['sub_state'] === 'auto-restart' => [__('Restarting'), 'amber'],
            $st['state'] === 'active' && $st['sub_state'] === 'running' => [__('Running'), 'green'],
            default => [ucfirst($st['state']), 'zinc'],
        };
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4">
    <flux:heading size="xl">{{ __('Apps') }}</flux:heading>
    @if (! $siteList)
        <flux:text>{{ __('You have no sites yet.') }}</flux:text>
    @else
        <div class="flex items-end gap-3">
            @if (count($siteList) > 1)
                <flux:select wire:model.live="site" :label="__('Site')" class="max-w-xs">
                    @foreach ($siteList as $s)
                        <flux:select.option :value="$s">{{ $s }}</flux:select.option>
                    @endforeach
                </flux:select>
            @endif
            <flux:button variant="primary" icon="plus" wire:click="edit('')">{{ __('Add app') }}</flux:button>
        </div>
        <flux:text size="sm">{{ __('Processes that keep running: queue workers, WebSocket servers, or an app in Go, Rust, Node… that serves part or all of :site. They run as the site\'s account within its limits and are restarted if they exit.', ['site' => $site]) }}</flux:text>
        @if ($agentError)
            <flux:callout variant="warning" icon="exclamation-triangle">{{ $agentError }}</flux:callout>
        @endif
        @if ($error && ! $editing)
            <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $error }}</pre></flux:callout>
        @endif

        <flux:table>
            <flux:table.columns>
                <flux:table.column>{{ __('App') }}</flux:table.column>
                <flux:table.column>{{ __('Serves') }}</flux:table.column>
                <flux:table.column>{{ __('State') }}</flux:table.column>
                <flux:table.column>{{ __('Memory') }}</flux:table.column>
                <flux:table.column></flux:table.column>
            </flux:table.columns>
            <flux:table.rows>
                @forelse ($apps as $a)
                    @php([$label, $color] = $this->state($a))
                    <flux:table.row :key="$a['name']" data-test="app">
                        <flux:table.cell>
                            <div class="font-medium">{{ $a['name'] }}</div>
                            <div class="text-xs text-zinc-500">{{ __($this::KINDS[$a['kind']] ?? $a['kind']) }}</div>
                        </flux:table.cell>
                        <flux:table.cell class="font-mono text-xs">
                            @if ($a['path'] ?? '')
                                {{ $site }}{{ $a['path'] === '/' ? '/' : $a['path'] }}
                            @else
                                <span class="text-zinc-500">{{ __('not reachable from outside') }}</span>
                            @endif
                            @if ($a['port'] ?? 0)
                                <div class="text-zinc-500">127.0.0.1:{{ $a['port'] }}</div>
                            @endif
                        </flux:table.cell>
                        <flux:table.cell>
                            <flux:badge size="sm" :color="$color">{{ $label }}</flux:badge>
                            @if (($a['status']['state'] ?? '') === 'active' && ($a['status']['since'] ?? 0))
                                <div class="text-xs text-zinc-500">{{ __('for :t', ['t' => \Illuminate\Support\Carbon::createFromTimestamp($a['status']['since'])->diffForHumans(syntax: \Carbon\CarbonInterface::DIFF_ABSOLUTE, short: true)]) }}@if ($a['status']['restarts'] ?? 0), {{ trans_choice(':n restart|:n restarts', $a['status']['restarts'], ['n' => $a['status']['restarts']]) }}@endif</div>
                            @endif
                        </flux:table.cell>
                        <flux:table.cell class="text-xs">
                            {{ ($a['status']['memory_bytes'] ?? 0) ? \Illuminate\Support\Number::fileSize($a['status']['memory_bytes']) : '—' }}
                            @if ($a['memory_mb'] ?? 0)
                                <span class="text-zinc-500">/ {{ $a['memory_mb'] }} MB</span>
                            @endif
                        </flux:table.cell>
                        <flux:table.cell>
                            <div class="flex flex-wrap justify-end gap-1">
                                <flux:button size="sm" icon="document-text" wire:click="showLogs('{{ $a['name'] }}')">{{ __('Output') }}</flux:button>
                                @if ($a['enabled'])
                                    <flux:button size="sm" wire:click="action('{{ $a['name'] }}', 'restart')">{{ __('Restart') }}</flux:button>
                                    @unless ($a['path'] ?? '')
                                        <flux:button size="sm" wire:click="action('{{ $a['name'] }}', 'stop')">{{ __('Stop') }}</flux:button>
                                    @endunless
                                @else
                                    <flux:button size="sm" wire:click="action('{{ $a['name'] }}', 'start')">{{ __('Start') }}</flux:button>
                                @endif
                                <flux:button size="sm" wire:click="edit('{{ $a['name'] }}')">{{ __('Edit') }}</flux:button>
                                <flux:button size="sm" variant="danger" wire:click="confirmDelete('{{ $a['name'] }}')">{{ __('Delete') }}</flux:button>
                            </div>
                        </flux:table.cell>
                    </flux:table.row>
                @empty
                    <flux:table.row>
                        <flux:table.cell colspan="5">{{ __('No apps yet.') }}</flux:table.cell>
                    </flux:table.row>
                @endforelse
            </flux:table.rows>
        </flux:table>
    @endif

    <flux:modal name="app" class="max-w-2xl">
        <form wire:submit="save" class="space-y-4">
            <flux:heading size="lg">{{ $editing ? __('Edit :n', ['n' => $editing]) : __('New app') }}</flux:heading>
            <div class="grid grid-cols-2 gap-3">
                <flux:input wire:model="name" :label="__('Name')" placeholder="queue" :disabled="(bool) $editing" />
                <flux:select wire:model.live="kind" :label="__('Kind')">
                    @foreach ($this::KINDS as $k => $label)
                        <flux:select.option :value="$k">{{ __($label) }}</flux:select.option>
                    @endforeach
                </flux:select>
            </div>
            @if ($kind !== 'custom' && ! $php)
                <flux:callout variant="warning" icon="exclamation-triangle">{{ __('PHP is off for this site: turn it on on the Sites page to run artisan.') }}</flux:callout>
            @endif
            @if ($kind === 'custom')
                <flux:input wire:model="command" class="font-mono" :label="__('Start command')" placeholder="./target/release/myapp"
                    :description="__('Run with /bin/sh in the folder below. The app must listen on 127.0.0.1 at the port in $PORT (also given as $HOST and $PORT). E.g. ./server (Go), ./target/release/myapp-cli start (Rust/Loco), node server.js.')" />
            @else
                <flux:input wire:model="command" class="font-mono" :label="__('Extra arguments')" :placeholder="match ($kind) { 'laravel-queue' => '--queue=high,default --timeout=90', 'laravel-octane' => '--server=frankenphp --workers=4', default => '' }"
                    :description="match ($kind) {
                        'laravel-queue' => __('Runs php artisan queue:work --sleep=3 --tries=3 --max-time=3600 plus these. Workers keep your code in memory: restart them after deploying.'),
                        'laravel-horizon' => __('Runs php artisan horizon. Restart it after deploying.'),
                        'laravel-reverb' => __('Runs php artisan reverb:start on its own port. Browsers connect to wss://:site/app. In .env: REVERB_HOST=127.0.0.1, REVERB_PORT=(the port shown after saving), REVERB_SCHEME=http; VITE_REVERB_HOST=:site, VITE_REVERB_PORT=443, VITE_REVERB_SCHEME=https.', ['site' => $site]),
                        default => __('Runs php artisan octane:start on its own port; with path / it serves the whole site instead of PHP-FPM. Install Octane first (composer require laravel/octane, php artisan octane:install).'),
                    }" />
            @endif
            <div class="grid grid-cols-3 gap-3">
                <flux:input wire:model="dir" class="font-mono" :label="__('Folder')" :description="__('Inside ~/domains/:site/', ['site' => $site])" />
                @if (! in_array($kind, ['laravel-queue', 'laravel-horizon'], true))
                    <flux:input wire:model="path" class="font-mono" :label="__('Serves path')" placeholder="/" :description="__('/ = the whole site, /api = that path; empty = not reachable from outside')" />
                @endif
                <flux:input type="number" wire:model="memoryMb" :label="__('Memory limit (MB)')" :placeholder="__('account limit')" min="32" />
            </div>
            <flux:textarea wire:model="envText" rows="4" class="font-mono text-xs" :label="__('Environment')" placeholder="APP_ENV=production&#10;DATABASE_URL=postgres://…" :description="__('One NAME=value per line. Stored readable by root only; PORT and HOST are set by the panel.')" />
            <flux:checkbox wire:model="enabled" :label="__('Running (and started at boot)')" />
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle"><pre class="whitespace-pre-wrap text-xs">{{ $error }}</pre></flux:callout>
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button type="submit" variant="primary">{{ __('Save and start') }}</flux:button>
            </div>
        </form>
    </flux:modal>

    <flux:modal name="delete-app" class="max-w-md">
        <div class="space-y-4">
            <flux:heading size="lg">{{ __('Remove :n?', ['n' => $deleting]) }}</flux:heading>
            <flux:text>{{ __('The process is stopped and its service removed; a path it served goes back to the site\'s files. Your code is not touched.') }}</flux:text>
            @if ($error)
                <flux:callout variant="danger" icon="exclamation-triangle">{{ $error }}</flux:callout>
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button variant="danger" wire:click="delete">{{ __('Remove') }}</flux:button>
            </div>
        </div>
    </flux:modal>

    <flux:modal name="app-logs" class="w-full max-w-4xl">
        <div class="space-y-3">
            <div class="flex items-center justify-between pr-8">
                <flux:heading size="lg">{{ __('Output of :n', ['n' => $logsFor]) }}</flux:heading>
                <flux:button size="sm" icon="arrow-path" wire:click="refreshLogs">{{ __('Refresh') }}</flux:button>
            </div>
            <pre class="max-h-[60vh] overflow-auto rounded bg-zinc-950 p-3 text-xs text-zinc-100" data-test="app-logs">@forelse ($logLines as $l){{ $l }}
@empty{{ __('No output yet.') }}@endforelse</pre>
        </div>
    </flux:modal>
</div>
