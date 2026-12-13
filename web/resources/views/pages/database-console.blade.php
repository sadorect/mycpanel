<?php

use App\Audit\AuditLogger;
use App\Enums\DatabaseStatus;
use App\Models\HostedDatabase;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Attributes\Url;
use Livewire\Component;

/**
 * Browse a database and run SQL in it. The agent runs everything as a
 * temporary login with the database's own rights, never as an
 * administrator: nothing here can do more than the site itself.
 */
new #[Title('Database')] class extends Component {
    public const PAGE = 50;

    public HostedDatabase $database;

    #[Url]
    public string $table = '';

    #[Url]
    public int $page = 1;

    public string $sql = '';
    public ?array $tables = null;
    public ?array $browse = null;
    public ?array $columns = null;
    public ?array $result = null;
    public ?string $error = null;

    public function mount(HostedDatabase $database): void
    {
        $this->authorizeDb($database);
        $this->database = $database;
        $this->loadTables();
        if ($this->table !== '') {
            $this->open($this->table, max(1, $this->page));
        }
    }

    private function authorizeDb(HostedDatabase $db): void
    {
        abort_unless(Auth::user()->isAdmin() || $db->owner_id === Auth::id(), 403);
        abort_unless($db->status === DatabaseStatus::Active, 404);
    }

    private function mysql(): bool
    {
        return $this->database->engine === 'mysql';
    }

    /** A quoted identifier. */
    public function ident(string $name): string
    {
        return $this->mysql() ? '`'.str_replace('`', '``', $name).'`' : '"'.str_replace('"', '""', $name).'"';
    }

    private function quote(string $value): string
    {
        // MySQL treats \ as an escape; PostgreSQL (standard strings) does not
        $value = $this->mysql() ? str_replace(['\\', "'"], ['\\\\', "''"], $value) : str_replace("'", "''", $value);

        return "'".$value."'";
    }

    private function run(string $sql, int $max = 500): ?array
    {
        try {
            return app(AgentClient::class)->queryDatabase($this->database->engine, $this->database->name, $sql, $max);
        } catch (AgentException $e) {
            if (! $e->isPermanent() && ! in_array($e->getCode(), [422, 500, 502], true)) {
                report($e);
                $this->error = __('The host agent is not reachable.');
            } else {
                $this->error = $e->detail();
            }

            return null;
        }
    }

    public function loadTables(): void
    {
        $this->authorizeDb($this->database);
        $this->error = null;
        $sql = $this->mysql()
            ? 'SELECT TABLE_NAME, TABLE_ROWS, DATA_LENGTH + INDEX_LENGTH, TABLE_TYPE FROM information_schema.TABLES WHERE TABLE_SCHEMA = DATABASE() ORDER BY TABLE_NAME'
            : "SELECT c.relname, GREATEST(c.reltuples, 0)::bigint, pg_total_relation_size(c.oid), CASE c.relkind WHEN 'v' THEN 'VIEW' ELSE 'BASE TABLE' END FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public' AND c.relkind IN ('r', 'p', 'v', 'm') ORDER BY 1";
        $res = $this->run($sql, 5000);
        $this->tables = $res ? array_map(fn ($r) => ['name' => $r[0], 'rows' => (int) $r[1], 'bytes' => (int) $r[2], 'view' => $r[3] === 'VIEW'], $res['results'][0]['rows'] ?? []) : [];
    }

    public function open(string $table, int $page = 1): void
    {
        $this->authorizeDb($this->database);
        // only a table the database has, so the name is never made up
        abort_unless(in_array($table, array_column($this->tables ?? [], 'name'), true), 404);
        $this->error = null;
        $this->result = null;
        $this->table = $table;
        $this->page = max(1, $page);
        $cols = $this->run(($this->mysql()
            ? 'SELECT COLUMN_NAME, COLUMN_TYPE, IS_NULLABLE, COLUMN_KEY, COLUMN_DEFAULT FROM information_schema.COLUMNS WHERE TABLE_SCHEMA = DATABASE() AND TABLE_NAME = '
            : "SELECT column_name, data_type, is_nullable, '', column_default FROM information_schema.columns WHERE table_schema = 'public' AND table_name = ").$this->quote($table).' ORDER BY ORDINAL_POSITION');
        $this->columns = $cols['results'][0]['rows'] ?? [];
        $res = $this->run('SELECT * FROM '.$this->ident($table).' LIMIT '.(self::PAGE + 1).' OFFSET '.(($this->page - 1) * self::PAGE), self::PAGE + 1);
        $set = $res['results'][0] ?? null;
        $this->browse = $set ? ['columns' => $set['columns'], 'rows' => array_slice($set['rows'], 0, self::PAGE), 'more' => count($set['rows']) > self::PAGE] : null;
    }

    public function close(): void
    {
        $this->reset('table', 'browse', 'columns');
        $this->page = 1;
    }

    public function execute(): void
    {
        $this->authorizeDb($this->database);
        $this->validate(['sql' => ['required', 'string', 'max:1000000']]);
        $this->error = null;
        $this->result = $this->run($this->sql);
        AuditLogger::record('database.query', $this->database->owner, ['engine' => $this->database->engine, 'name' => $this->database->name,
            'sql' => mb_substr($this->sql, 0, 200), 'ok' => $this->result !== null]);
        // the statement may have made or dropped tables
        $err = $this->error;
        $this->loadTables();
        $this->error = $err;
    }

    public static function bytes(int $b): string
    {
        return $b >= 1048576 ? number_format($b / 1048576, 1).' MB' : number_format($b / 1024, $b < 10240 ? 1 : 0).' KB';
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-5">
    <div class="flex flex-wrap items-center justify-between gap-3">
        <div>
            <x-page-header icon="circle-stack" :title="$database->name" heading-class="font-mono" />
            <flux:text>{{ $database->engineLabel() }} · {{ __('Runs with the database\'s own rights, like your site.') }}</flux:text>
        </div>
        <flux:button size="sm" icon="key" :href="route('databases.access', $database)" wire:navigate>{{ __('Logins & remote access') }}</flux:button>
    </div>

    @if ($error)
        <flux:callout variant="danger" icon="exclamation-triangle" data-test="db-error"><pre class="whitespace-pre-wrap font-mono text-xs">{{ $error }}</pre></flux:callout>
    @endif

    <div class="grid gap-5 lg:grid-cols-[16rem_1fr]">
        <div class="rounded-lg border border-zinc-200 dark:border-zinc-700">
            <div class="flex items-center justify-between border-b border-zinc-200 px-3 py-2 dark:border-zinc-700">
                <flux:heading>{{ __('Tables') }}</flux:heading>
                <flux:button size="xs" variant="ghost" icon="arrow-path" wire:click="loadTables" :aria-label="__('Reload')" />
            </div>
            @if (empty($tables))
                <flux:text size="sm" class="p-3">{{ __('No tables yet.') }}</flux:text>
            @else
                <ul class="max-h-[70vh] overflow-auto py-1 text-sm">
                    @foreach ($tables as $t)
                        <li>
                            <button type="button" wire:click="open(@js($t['name']))" @class(['flex w-full items-baseline justify-between gap-2 px-3 py-1 text-left hover:bg-zinc-100 dark:hover:bg-zinc-800', 'bg-zinc-100 font-medium dark:bg-zinc-800' => $t['name'] === $table])>
                                <span class="truncate font-mono text-xs">{{ $t['name'] }}@if ($t['view']) <span class="text-zinc-500">(view)</span>@endif</span>
                                <span class="shrink-0 text-xs tabular-nums text-zinc-500" title="{{ __('estimated rows') }}">{{ number_format($t['rows']) }}</span>
                            </button>
                        </li>
                    @endforeach
                </ul>
            @endif
        </div>

        <div class="flex min-w-0 flex-col gap-5">
            <form wire:submit="execute" class="space-y-2">
                <flux:textarea wire:model="sql" rows="5" class="font-mono text-sm" :label="__('SQL')" placeholder="SELECT * FROM …" />
                <div class="flex items-center justify-between gap-3">
                    <flux:text size="sm">{{ __('Several statements may be separated by ;. At most 500 rows per result are shown.') }}</flux:text>
                    <flux:button type="submit" variant="primary" icon="play">{{ __('Run') }}</flux:button>
                </div>
            </form>

            @if ($result)
                <div class="space-y-4" data-test="db-result">
                    <flux:text size="sm">{{ __('Done in :ms ms.', ['ms' => $result['duration_ms']]) }}</flux:text>
                    @forelse ($result['results'] as $set)
                        @if (count($set['columns']) === 0)
                            <flux:text size="sm" class="font-mono">{{ $set['command'] ?? __('Statement ran.') }}</flux:text>
                        @else
                            @include('pages.partials.db-rows', ['cols' => $set['columns'], 'rows' => $set['rows']])
                            <flux:text size="sm">{{ trans_choice(':n row|:n rows', count($set['rows']), ['n' => count($set['rows'])]) }}@if ($set['truncated']) · {{ __('more rows were not shown') }}@endif</flux:text>
                        @endif
                    @empty
                        <flux:text size="sm">{{ __('The statements ran; none returned rows.') }}</flux:text>
                    @endforelse
                </div>
            @endif

            @if ($browse)
                <div class="space-y-3" data-test="db-browse">
                    <div class="flex flex-wrap items-center justify-between gap-2">
                        <flux:heading size="lg" class="font-mono">{{ $table }}</flux:heading>
                        <div class="flex items-center gap-2">
                            <flux:button size="sm" icon="chevron-left" :disabled="$page <= 1" wire:click="open(@js($table), {{ $page - 1 }})">{{ __('Previous') }}</flux:button>
                            <flux:text size="sm" class="tabular-nums">{{ __('Page :p', ['p' => $page]) }}</flux:text>
                            <flux:button size="sm" icon-trailing="chevron-right" :disabled="! $browse['more']" wire:click="open(@js($table), {{ $page + 1 }})">{{ __('Next') }}</flux:button>
                            <flux:button size="sm" variant="ghost" icon="x-mark" wire:click="close" :aria-label="__('Close')" />
                        </div>
                    </div>
                    @if ($columns)
                        <details>
                            <summary class="cursor-pointer text-sm text-zinc-600 dark:text-zinc-400">{{ trans_choice(':n column|:n columns', count($columns), ['n' => count($columns)]) }}</summary>
                            <table class="mt-2 text-sm">
                                <thead><tr class="text-left text-zinc-500"><th class="pr-4">{{ __('Column') }}</th><th class="pr-4">{{ __('Type') }}</th><th class="pr-4">{{ __('Null') }}</th><th class="pr-4">{{ __('Key') }}</th><th>{{ __('Default') }}</th></tr></thead>
                                <tbody>
                                    @foreach ($columns as $c)
                                        <tr class="border-t border-zinc-100 dark:border-zinc-800"><td class="pr-4 font-mono text-xs">{{ $c[0] }}</td><td class="pr-4 font-mono text-xs">{{ $c[1] }}</td><td class="pr-4">{{ $c[2] }}</td><td class="pr-4">{{ $c[3] }}</td><td class="font-mono text-xs">{{ $c[4] ?? '' }}</td></tr>
                                    @endforeach
                                </tbody>
                            </table>
                        </details>
                    @endif
                    @if (count($browse['rows']) === 0)
                        <flux:text size="sm">{{ $page > 1 ? __('No more rows.') : __('The table is empty.') }}</flux:text>
                    @else
                        @include('pages.partials.db-rows', ['cols' => $browse['columns'], 'rows' => $browse['rows']])
                    @endif
                </div>
            @endif
        </div>
    </div>
</div>
