<?php

use App\Models\AuditLog;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Attributes\Url;
use Livewire\Component;
use Livewire\WithPagination;

new #[Title('Audit log')] class extends Component {
    use WithPagination;

    private const CATEGORIES = ['auth', 'security', 'user', 'admin'];

    #[Url(except: '')]
    public string $search = '';

    #[Url(except: '')]
    public string $category = '';

    #[Url(except: '')]
    public string $from = '';

    #[Url(except: '')]
    public string $to = '';

    public function updating(string $property): void
    {
        if (in_array($property, ['search', 'category', 'from', 'to'], true)) {
            $this->resetPage();
        }
    }

    public function with(): array
    {
        abort_unless(Auth::user()?->isAdmin(), 403);

        $date = fn (string $v) => preg_match('/^\d{4}-\d{2}-\d{2}$/', $v) ? Carbon::parse($v) : null;

        $logs = AuditLog::query()
            ->when(trim($this->search) !== '', function ($q) {
                $term = '%'.str_replace(['%', '_'], ['\%', '\_'], trim($this->search)).'%';
                $q->where(fn ($q) => $q->where('actor_email', 'like', $term)
                    ->orWhere('subject_email', 'like', $term)
                    ->orWhere('ip', 'like', $term)
                    ->orWhere('metadata', 'like', $term));
            })
            // Only known categories are used, so the prefix can't be tampered into a wildcard.
            ->when(in_array($this->category, self::CATEGORIES, true), fn ($q) => $q->where('event', 'like', $this->category.'.%'))
            ->when($date($this->from), fn ($q, $d) => $q->where('created_at', '>=', $d->startOfDay()))
            ->when($date($this->to), fn ($q, $d) => $q->where('created_at', '<=', $d->endOfDay()))
            ->latest('id')
            ->paginate(25);

        return ['logs' => $logs, 'categories' => self::CATEGORIES];
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4">
    <x-page-header icon="shield-check" :title="__('Audit log')" />
    <div class="flex flex-wrap items-end gap-3">
        <flux:input wire:model.live.debounce.300ms="search" :label="__('Search')" icon="magnifying-glass" :placeholder="__('Email, IP or detail')" class="max-w-sm" />
        <flux:select wire:model.live="category" :label="__('Category')" class="max-w-40">
            <flux:select.option value="">{{ __('All') }}</flux:select.option>
            @foreach ($categories as $c)
                <flux:select.option :value="$c">{{ ucfirst($c) }}</flux:select.option>
            @endforeach
        </flux:select>
        <flux:input wire:model.live="from" type="date" :label="__('From')" class="max-w-44" />
        <flux:input wire:model.live="to" type="date" :label="__('To')" class="max-w-44" />
    </div>

    <flux:table :paginate="$logs">
        <flux:table.columns>
            <flux:table.column>{{ __('When') }}</flux:table.column>
            <flux:table.column>{{ __('Event') }}</flux:table.column>
            <flux:table.column>{{ __('Actor') }}</flux:table.column>
            <flux:table.column>{{ __('Subject') }}</flux:table.column>
            <flux:table.column>{{ __('IP') }}</flux:table.column>
            <flux:table.column>{{ __('Details') }}</flux:table.column>
        </flux:table.columns>
        <flux:table.rows>
            @forelse ($logs as $log)
                <flux:table.row :key="$log->id" data-test="audit-row">
                    <flux:table.cell class="whitespace-nowrap" :title="$log->created_at?->toIso8601String()">{{ $log->created_at?->diffForHumans() }}</flux:table.cell>
                    <flux:table.cell><flux:badge size="sm" :color="$log->isWarning() ? 'red' : 'zinc'">{{ $log->event }}</flux:badge></flux:table.cell>
                    <flux:table.cell>{{ $log->actor_email ?? __('guest / system') }}</flux:table.cell>
                    <flux:table.cell>
                        {{ $log->subject_email ?? '—' }}
                        @if ($log->subject_email && ! $log->subject_id)
                            <span class="text-xs text-zinc-500">({{ __('deleted') }})</span>
                        @endif
                    </flux:table.cell>
                    <flux:table.cell class="whitespace-nowrap">{{ $log->ip ?? '—' }}</flux:table.cell>
                    <flux:table.cell class="text-sm text-zinc-600 dark:text-zinc-400">
                        @foreach ($log->metadata ?? [] as $k => $v)
                            <span class="me-2"><span class="font-medium">{{ $k }}:</span> {{ is_array($v) ? json_encode($v) : var_export($v, true) }}</span>
                        @endforeach
                    </flux:table.cell>
                </flux:table.row>
            @empty
                <flux:table.row>
                    <flux:table.cell colspan="6" class="text-center text-zinc-500">{{ __('No audit entries match.') }}</flux:table.cell>
                </flux:table.row>
            @endforelse
        </flux:table.rows>
    </flux:table>
</div>
