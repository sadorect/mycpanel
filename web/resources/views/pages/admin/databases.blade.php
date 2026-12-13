<?php

use App\Hosting\PlanLimits;
use App\Audit\AuditLogger;
use App\Enums\DatabaseStatus;
use App\Enums\DomainStatus;
use App\Jobs\DeleteDatabase;
use App\Livewire\Concerns\RevealsDatabasePasswords;
use App\Models\Domain;
use App\Models\HostedDatabase;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Illuminate\Support\Facades\Cache;
use Illuminate\Support\Number;
use Illuminate\Support\Str;
use Illuminate\Validation\Rule;
use Livewire\Attributes\Title;
use Livewire\Component;
use Livewire\WithPagination;

new #[Title('Databases')] class extends Component {
    use RevealsDatabasePasswords, WithPagination;

    public const SUFFIX_RE = '/^[a-z0-9]+(_[a-z0-9]+)*$/';

    public string $engine = '';
    public string $account = '';   // system user of an active site
    public string $suffix = '';

    public ?array $preview = null;
    public ?string $previewError = null;

    public ?int $deletingId = null;
    public string $confirmText = '';
    public ?array $deletePreview = null;

    public function mount(): void
    {
        $this->engine = (string) (collect($this->engines())->firstWhere('error', null)['engine'] ?? '');
    }

    /** Configured engines and whether each answers (cached briefly). */
    public function engines(): array
    {
        return Cache::remember('agent.db_engines', 60, function () {
            try {
                return app(AgentClient::class)->databaseEngines();
            } catch (AgentException $e) {
                report($e);

                return [];
            }
        });
    }

    /** Hosting accounts that may own databases: system users of active sites. */
    public function accounts()
    {
        return Domain::with('owner')->where('status', DomainStatus::Active)->whereNotNull('owner_id')
            ->orderBy('system_user')->get()->unique('system_user')->values();
    }

    public function fullName(): string
    {
        return $this->account !== '' && $this->suffix !== '' ? $this->account.'_'.$this->suffix : '';
    }

    public function updated($property): void
    {
        if (in_array($property, ['engine', 'account', 'suffix'], true)) {
            $this->suffix = Str::lower(trim($this->suffix));
            $this->preview = null;
            $this->previewError = null;
        }
    }

    protected function rules(): array
    {
        $usable = collect($this->engines())->whereNull('error')->pluck('engine')->all();

        return [
            'engine' => ['required', Rule::in($usable)],
            'account' => ['required', Rule::in($this->accounts()->pluck('system_user')->all())],
            'suffix' => ['required', 'string', 'regex:'.self::SUFFIX_RE, function ($attr, $value, $fail) {
                $name = $this->fullName();
                if (strlen($name) > 32) {
                    $fail(__('The full name :name is longer than 32 characters.', ['name' => $name]));
                } elseif (HostedDatabase::where('engine', $this->engine)->where('name', $name)->exists()) {
                    $fail(__(':name already exists.', ['name' => $name]));
                }
            }],
        ];
    }

    protected function messages(): array
    {
        return [
            'engine.in' => __('Choose a database server that is configured and reachable.'),
            'account.in' => __('Choose the system user of an active site.'),
            'suffix.regex' => __('Lowercase letters and digits, words separated by single underscores (e.g. wp or shop_live).'),
        ];
    }

    /** The owner's plan may cap their number of databases. */
    private function planRefusal(): ?string
    {
        return app(PlanLimits::class)->refusal($this->accounts()->firstWhere('system_user', $this->account)?->owner, 'databases');
    }

    public function previewCreate(): void
    {
        $this->authorizeAdmin();
        $this->validate();
        $this->reset('preview', 'previewError');
        if ($this->previewError = $this->planRefusal()) {
            return;
        }
        try {
            $this->preview = app(AgentClient::class)->createDatabase($this->engine, $this->account, $this->fullName(), dryRun: true);
        } catch (AgentException $e) {
            report($e);
            $this->previewError = $e->isPermanent() || $e->getCode() === 502 ? $e->detail() : __('The host agent is not reachable.');
        }
    }

    public function create(): void
    {
        $this->authorizeAdmin();
        abort_unless($this->preview !== null, 422, __('Preview the change first.'));
        $this->validate();
        if ($this->previewError = $this->planRefusal()) {
            $this->preview = null;

            return;
        }

        try {
            $res = app(AgentClient::class)->createDatabase($this->engine, $this->account, $this->fullName());
        } catch (AgentException $e) {
            report($e);
            $this->previewError = $e->isPermanent() || $e->getCode() === 502 ? $e->detail() : __('The host agent is not reachable.');
            $this->preview = null;

            return;
        }

        $owner = $this->accounts()->firstWhere('system_user', $this->account)->owner;
        $db = HostedDatabase::create(['engine' => $this->engine, 'name' => $this->fullName(), 'owner_id' => $owner->id, 'system_user' => $this->account]);
        AuditLogger::record('database.created', $owner, ['engine' => $db->engine, 'name' => $db->name, 'agent_status' => $res['status'] ?? null]);
        Cache::forget('agent.db_list');
        $this->reset('suffix', 'preview', 'previewError');

        if (! empty($res['password'])) {
            $this->reveal($db, $res['password']);
        } else {
            // "unchanged": it already existed on the host (e.g. a lost panel row); no password to show
            Flux::toast(variant: 'warning', text: __(':name already existed on the server; reset its password to get one.', ['name' => $db->name]));
        }
    }

    public function resetPassword(int $id): mixed
    {
        $this->authorizeAdmin();
        $db = HostedDatabase::findOrFail($id);
        abort_unless($db->status === DatabaseStatus::Active, 422);

        return $this->resetPasswordFor($db, route('admin.databases'));
    }

    public function confirmDelete(int $id): void
    {
        $this->authorizeAdmin();
        $db = HostedDatabase::findOrFail($id);
        abort_unless($db->status === DatabaseStatus::Active, 422);

        $this->deletingId = $id;
        $this->confirmText = '';
        $this->resetErrorBag();
        try {
            $this->deletePreview = app(AgentClient::class)->deleteDatabase($db->engine, $db->name, dryRun: true);
        } catch (AgentException $e) {
            report($e);
            $this->deletePreview = ['steps' => [], 'notes' => [$e->isPermanent() ? $e->detail() : __('The host agent is not reachable.')]];
        }
        Flux::modal('delete-database')->show();
    }

    public function delete(): void
    {
        $this->authorizeAdmin();
        $db = HostedDatabase::findOrFail($this->deletingId);
        abort_unless($db->status === DatabaseStatus::Active, 422);
        $this->resetErrorBag('confirmText');
        if ($this->confirmText !== $db->name) {
            $this->addError('confirmText', __('Type the database name exactly to confirm.'));

            return;
        }

        $db->forceFill(['status' => DatabaseStatus::Deleting, 'last_error' => null])->save();
        AuditLogger::record('database.delete_requested', $db->owner, ['engine' => $db->engine, 'name' => $db->name]);
        DeleteDatabase::dispatch($db->id, Auth::id());

        $this->reset('deletingId', 'confirmText', 'deletePreview');
        Flux::modal('delete-database')->close();
        Flux::toast(variant: 'success', text: __('Backing up and deleting :name…', ['name' => $db->name]));
    }

    private function authorizeAdmin(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
    }

    public function with(): array
    {
        $this->authorizeAdmin();
        $dbs = HostedDatabase::with('owner')->orderBy('name')->paginate(25);
        $sizes = Cache::remember('agent.db_list', 60, function () {
            try {
                return collect(app(AgentClient::class)->databases())->mapWithKeys(fn ($d) => [$d['engine'].':'.$d['name'] => $d['size_bytes'] ?? null])->all();
            } catch (AgentException $e) {
                report($e);

                return [];
            }
        });

        return [
            'databases' => $dbs,
            'sizes' => $sizes,
            'engineList' => $this->engines(),
            'accountList' => $this->accounts(),
            'busy' => $dbs->getCollection()->contains(fn ($d) => $d->status === DatabaseStatus::Deleting),
            'deleting' => $this->deletingId ? HostedDatabase::find($this->deletingId) : null,
        ];
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-6" @if ($busy) wire:poll.3s @endif>
    <x-page-header icon="circle-stack" :title="__('Databases')" />
    <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
        <flux:heading size="lg" class="mb-3">{{ __('Add a database') }}</flux:heading>
        @if (! $engineList)
            <flux:callout variant="warning" icon="exclamation-triangle" :heading="__('No database servers available')">
                {{ __('The agent reports no configured database server. Start it with --databases mysql,postgresql.') }}
            </flux:callout>
        @else
            @foreach ($engineList as $e)
                @if (! empty($e['error']))
                    <flux:text class="mb-2 text-amber-600">{{ __(':engine is configured but not reachable: :error', ['engine' => \App\Models\HostedDatabase::ENGINES[$e['engine']] ?? $e['engine'], 'error' => $e['error']]) }}</flux:text>
                @endif
            @endforeach
            <form wire:submit="previewCreate" class="grid gap-3 md:grid-cols-4 md:items-end">
                <flux:select wire:model.live="engine" :label="__('Server')">
                    @foreach ($engineList as $e)
                        @if (empty($e['error']))
                            <flux:select.option :value="$e['engine']">{{ \App\Models\HostedDatabase::ENGINES[$e['engine']] ?? $e['engine'] }} {{ $e['version'] ?? '' }}</flux:select.option>
                        @endif
                    @endforeach
                </flux:select>
                <flux:select wire:model.live="account" :label="__('Hosting account')" :placeholder="__('System user of a site')">
                    @foreach ($accountList as $a)
                        <flux:select.option :value="$a->system_user">{{ $a->system_user }} ({{ $a->owner?->email }})</flux:select.option>
                    @endforeach
                </flux:select>
                <flux:input wire:model.blur="suffix" :label="__('Name')" placeholder="wp" autocomplete="off"
                    :description="$this->fullName() ? __('Database and login: :n', ['n' => $this->fullName()]) : __('Prefixed with the account name')" />
                <flux:button type="submit" variant="primary">{{ __('Preview') }}</flux:button>
            </form>
            @if ($accountList->isEmpty())
                <flux:text class="mt-2 text-amber-600">{{ __('Databases belong to a hosting account: create a site first.') }}</flux:text>
            @endif
        @endif

        @if ($previewError)
            <flux:callout class="mt-4" variant="danger" icon="exclamation-triangle" :heading="__('The agent refused this change')">
                <pre class="whitespace-pre-wrap text-xs">{{ $previewError }}</pre>
            </flux:callout>
        @endif
        @if ($preview)
            <div class="mt-4 space-y-3" data-test="db-preview">
                <flux:text>{{ __('The agent will:') }}</flux:text>
                <ol class="list-decimal space-y-1 ps-6 text-sm">
                    @foreach ($preview['steps'] ?? [] as $step)
                        <li>{{ $step }}</li>
                    @endforeach
                </ol>
                <flux:text size="sm">{{ __('A strong password is generated and shown once.') }}</flux:text>
                <flux:button wire:click="create" variant="primary" icon="check">{{ __('Create :name', ['name' => $this->fullName()]) }}</flux:button>
            </div>
        @endif
    </div>

    <flux:table :paginate="$databases">
        <flux:table.columns>
            <flux:table.column>{{ __('Database') }}</flux:table.column>
            <flux:table.column>{{ __('Server') }}</flux:table.column>
            <flux:table.column>{{ __('Owner') }}</flux:table.column>
            <flux:table.column>{{ __('Size') }}</flux:table.column>
            <flux:table.column>{{ __('Status') }}</flux:table.column>
            <flux:table.column></flux:table.column>
        </flux:table.columns>
        <flux:table.rows>
            @forelse ($databases as $db)
                @php($size = $sizes[$db->engine.':'.$db->name] ?? null)
                <flux:table.row :key="$db->id" data-test="db-row">
                    <flux:table.cell class="font-medium">{{ $db->name }}</flux:table.cell>
                    <flux:table.cell>{{ $db->engineLabel() }}</flux:table.cell>
                    <flux:table.cell>{{ $db->owner?->email ?? __('(deleted account)') }} <span class="text-xs text-zinc-500">{{ $db->system_user }}</span></flux:table.cell>
                    <flux:table.cell>{{ $size === null ? '—' : \Illuminate\Support\Number::fileSize($size) }}</flux:table.cell>
                    <flux:table.cell>
                        <flux:badge size="sm" :color="$db->status->color()">{{ $db->status->value }}</flux:badge>
                        @if ($db->last_error)
                            <details class="mt-1 max-w-md text-xs text-red-600">
                                <summary class="cursor-pointer">{{ __('Error') }}</summary>
                                <pre class="whitespace-pre-wrap">{{ $db->last_error }}</pre>
                            </details>
                        @endif
                    </flux:table.cell>
                    <flux:table.cell>
                        @if ($db->status === \App\Enums\DatabaseStatus::Active)
                            <flux:button size="sm" wire:click="resetPassword({{ $db->id }})">{{ __('Reset password') }}</flux:button>
                            <flux:button size="sm" icon="table-cells" :href="route('databases.console', $db)" wire:navigate>{{ __('Open') }}</flux:button>
                            <flux:button size="sm" :href="route('databases.access', $db)" wire:navigate>{{ __('Logins & remote') }}</flux:button>
                            <flux:button size="sm" variant="danger" wire:click="confirmDelete({{ $db->id }})">{{ __('Delete') }}</flux:button>
                        @endif
                    </flux:table.cell>
                </flux:table.row>
            @empty
                <flux:table.row>
                    <flux:table.cell colspan="6" class="text-center text-zinc-500">{{ __('No databases yet.') }}</flux:table.cell>
                </flux:table.row>
            @endforelse
        </flux:table.rows>
    </flux:table>

    <x-db-password-modal :revealed="$revealed" />

    <flux:modal name="delete-database" class="max-w-xl">
        @if ($deleting)
            <form wire:submit="delete" class="space-y-4">
                <flux:heading size="lg">{{ __('Delete :name?', ['name' => $deleting->name]) }}</flux:heading>
                <flux:text>{{ __('The database is dumped to the server first, then the database and its login are dropped. Open connections are closed.') }}</flux:text>
                @if ($deletePreview)
                    <ol class="list-decimal space-y-1 ps-6 text-sm" data-test="db-delete-preview">
                        @foreach ($deletePreview['steps'] ?? [] as $step)
                            <li @class(['font-semibold text-red-600' => str_starts_with($step, 'drop')])>{{ $step }}</li>
                        @endforeach
                    </ol>
                    @foreach ($deletePreview['notes'] ?? [] as $note)
                        <flux:text class="text-amber-600">{{ $note }}</flux:text>
                    @endforeach
                @endif
                <flux:input wire:model="confirmText" :label="__('Type :name to confirm', ['name' => $deleting->name])" autocomplete="off" />
                <div class="flex justify-end gap-2">
                    <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                    <flux:button type="submit" variant="danger">{{ __('Delete') }}</flux:button>
                </div>
            </form>
        @endif
    </flux:modal>
</div>
