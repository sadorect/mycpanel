<?php

use App\Audit\AuditLogger;
use App\Jobs\ApplyPlanLimits;
use App\Models\Plan;
use Flux\Flux;
use Illuminate\Support\Facades\Auth;
use Illuminate\Validation\Rule;
use Livewire\Attributes\Title;
use Livewire\Component;

/** Hosting plans: what customers may create, and their accounts' resource limits. */
new #[Title('Hosting plans')] class extends Component {
    public ?int $editingId = null;
    public string $name = '';
    public string $description = '';
    /** @var array<string, string> what => maximum ('' = no limit) */
    public array $max = [];
    public string $maxMailboxMb = '';
    public bool $setLimits = false;
    /** @var array<string, int> */
    public array $limits = ['cpu_percent' => 0, 'memory_mb' => 0, 'tasks' => 0, 'disk_mb' => 0];

    private function authorizeAdmin(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
    }

    public function with(): array
    {
        $this->authorizeAdmin();

        return ['plans' => Plan::withCount('users')->orderBy('name')->get()];
    }

    public function edit(?int $id = null): void
    {
        $this->authorizeAdmin();
        $this->resetErrorBag();
        $plan = $id ? Plan::findOrFail($id) : new Plan;
        $this->editingId = $plan->id;
        $this->name = (string) $plan->name;
        $this->description = (string) $plan->description;
        foreach (array_keys(Plan::COUNTS) as $what) {
            $this->max[$what] = (string) ($plan->max($what) ?? '');
        }
        $this->maxMailboxMb = (string) ($plan->max_mailbox_mb ?? '');
        $this->setLimits = $plan->limits !== null;
        $this->limits = array_merge(['cpu_percent' => 0, 'memory_mb' => 0, 'tasks' => 0, 'disk_mb' => 0], $plan->limits ?? []);
        Flux::modal('plan')->show();
    }

    public function save(): void
    {
        $this->authorizeAdmin();
        $rules = [
            'name' => ['required', 'string', 'max:64', Rule::unique('plans', 'name')->ignore($this->editingId)],
            'description' => ['nullable', 'string', 'max:255'],
            'maxMailboxMb' => ['nullable', 'integer', 'min:1', 'max:1048576'],
            'limits.cpu_percent' => ['integer', 'min:0', 'max:100000'],
            'limits.memory_mb' => ['integer', 'min:0', 'max:16777216'],
            'limits.tasks' => ['integer', 'min:0', 'max:1000000'],
            'limits.disk_mb' => ['integer', 'min:0', 'max:1073741824'],
        ];
        foreach (array_keys(Plan::COUNTS) as $what) {
            $rules['max.'.$what] = ['nullable', 'integer', 'min:0', 'max:100000'];
        }
        $this->validate($rules, [], ['max.*' => __('maximum'), 'maxMailboxMb' => __('largest mailbox')]);

        $plan = $this->editingId ? Plan::findOrFail($this->editingId) : new Plan;
        $oldLimits = $plan->limits;
        $num = fn ($v) => $v === '' || $v === null ? null : (int) $v;
        $fields = ['name' => trim($this->name), 'description' => trim($this->description) ?: null, 'max_mailbox_mb' => $num($this->maxMailboxMb),
            'limits' => $this->setLimits ? array_map('intval', $this->limits) : null];
        foreach (array_keys(Plan::COUNTS) as $what) {
            $fields['max_'.$what] = $num($this->max[$what] ?? '');
        }
        $plan->fill($fields)->save();
        AuditLogger::record($this->editingId ? 'plan.updated' : 'plan.created', null, ['plan' => $plan->name] + $fields);

        // new limits reach every customer on the plan
        if ($plan->limits && $plan->limits !== $oldLimits) {
            foreach ($plan->users()->pluck('id') as $userId) {
                ApplyPlanLimits::dispatch($userId);
            }
        }
        Flux::modal('plan')->close();
        Flux::toast(variant: 'success', text: __('Plan :p saved.', ['p' => $plan->name]));
        $this->editingId = null;
    }

    public function delete(int $id): void
    {
        $this->authorizeAdmin();
        $plan = Plan::withCount('users')->findOrFail($id);
        if ($plan->users_count > 0) {
            Flux::toast(variant: 'danger', text: __('Move the customers of :p to another plan first.', ['p' => $plan->name]));

            return;
        }
        AuditLogger::record('plan.deleted', null, ['plan' => $plan->name]);
        $plan->delete();
        Flux::toast(variant: 'success', text: __('Plan deleted.'));
    }

    /** "CPU 100%, 512 MB memory": only the limits that are set. */
    public static function limitsSummary(array $l): string
    {
        $parts = array_filter([
            ($l['cpu_percent'] ?? 0) ? __('CPU :n%', ['n' => $l['cpu_percent']]) : null,
            ($l['memory_mb'] ?? 0) ? __(':n MB memory', ['n' => number_format($l['memory_mb'])]) : null,
            ($l['tasks'] ?? 0) ? __(':n processes', ['n' => number_format($l['tasks'])]) : null,
            ($l['disk_mb'] ?? 0) ? __(':n MB disk', ['n' => number_format($l['disk_mb'])]) : null,
        ]);

        return $parts ? implode(', ', $parts) : __('no limits');
    }

    public static function show(?int $v, string $unit = ''): string
    {
        return $v === null ? '∞' : number_format($v).$unit;
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-6">
    <div class="flex flex-wrap items-center justify-between gap-3">
        <div>
            <x-page-header icon="rectangle-stack" :title="__('Hosting plans')" />
            <flux:text>{{ __('What customers may create. Assign a plan to a customer on the Users page; customers without a plan have no limits.') }}</flux:text>
        </div>
        <flux:button variant="primary" icon="plus" wire:click="edit">{{ __('New plan') }}</flux:button>
    </div>

    @if ($plans->isEmpty())
        <flux:callout icon="information-circle">{{ __('No plans yet.') }}</flux:callout>
    @else
        <flux:table>
            <flux:table.columns>
                <flux:table.column>{{ __('Plan') }}</flux:table.column>
                @foreach (Plan::COUNTS as $label)
                    <flux:table.column align="end">{{ __($label) }}</flux:table.column>
                @endforeach
                <flux:table.column align="end">{{ __('Largest mailbox') }}</flux:table.column>
                <flux:table.column>{{ __('Resource limits') }}</flux:table.column>
                <flux:table.column align="end">{{ __('Customers') }}</flux:table.column>
                <flux:table.column></flux:table.column>
            </flux:table.columns>
            <flux:table.rows>
                @foreach ($plans as $plan)
                    <flux:table.row :key="$plan->id">
                        <flux:table.cell>
                            <div class="font-medium">{{ $plan->name }}</div>
                            @if ($plan->description)<flux:text size="sm">{{ $plan->description }}</flux:text>@endif
                        </flux:table.cell>
                        @foreach (array_keys(Plan::COUNTS) as $what)
                            <flux:table.cell align="end" class="tabular-nums">{{ $this::show($plan->max($what)) }}</flux:table.cell>
                        @endforeach
                        <flux:table.cell align="end" class="tabular-nums">{{ $this::show($plan->max_mailbox_mb, ' MB') }}</flux:table.cell>
                        <flux:table.cell>
                            @if ($plan->limits)
                                <flux:text size="sm">{{ $this::limitsSummary($plan->limits) }}</flux:text>
                            @else
                                <flux:text size="sm">{{ __('left as they are') }}</flux:text>
                            @endif
                        </flux:table.cell>
                        <flux:table.cell align="end" class="tabular-nums">{{ $plan->users_count }}</flux:table.cell>
                        <flux:table.cell align="end">
                            <flux:button size="sm" variant="ghost" icon="pencil-square" wire:click="edit({{ $plan->id }})" :aria-label="__('Edit')" />
                            <flux:button size="sm" variant="ghost" icon="trash" wire:click="delete({{ $plan->id }})" wire:confirm="{{ __('Delete this plan?') }}" :aria-label="__('Delete')" />
                        </flux:table.cell>
                    </flux:table.row>
                @endforeach
            </flux:table.rows>
        </flux:table>
    @endif

    <flux:modal name="plan" class="w-full max-w-2xl">
        <form wire:submit="save" class="space-y-5">
            <flux:heading size="lg">{{ $editingId ? __('Edit plan') : __('New plan') }}</flux:heading>
            <div class="grid gap-4 sm:grid-cols-2">
                <flux:input wire:model="name" :label="__('Name')" required />
                <flux:input wire:model="description" :label="__('Description')" />
            </div>
            <div>
                <flux:heading>{{ __('Maximums') }}</flux:heading>
                <flux:text size="sm">{{ __('Leave empty for no limit.') }}</flux:text>
                <div class="mt-2 grid gap-4 sm:grid-cols-3">
                    @foreach (Plan::COUNTS as $what => $label)
                        <flux:input type="number" min="0" wire:model="max.{{ $what }}" :label="__($label)" placeholder="∞" />
                    @endforeach
                    <flux:input type="number" min="1" wire:model="maxMailboxMb" :label="__('Largest mailbox (MB)')" placeholder="∞" />
                </div>
            </div>
            <div class="space-y-3">
                <flux:switch wire:model.live="setLimits" :label="__('Set the resource limits of the customers\' accounts')" :description="__('Off: accounts keep the server defaults or limits set by hand.')" />
                @if ($setLimits)
                    <div class="grid gap-4 sm:grid-cols-4">
                        @foreach (Plan::LIMITS as $k => $label)
                            <flux:input type="number" min="0" wire:model="limits.{{ $k }}" :label="__($label)" />
                        @endforeach
                    </div>
                    <flux:text size="sm">{{ __('0 means no limit. Saving applies the limits to every customer on the plan.') }}</flux:text>
                @endif
            </div>
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                <flux:button type="submit" variant="primary">{{ __('Save') }}</flux:button>
            </div>
        </form>
    </flux:modal>
</div>
