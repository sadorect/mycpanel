<?php

use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

new #[Title('Logs')] class extends Component {
    public array $units = [];
    public string $unit = '';
    public int $lines = 100;
    public string $priority = '';
    public string $grep = '';
    public bool $follow = false;
    public array $output = [];
    public ?string $error = null;

    public function mount(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);

        try {
            $this->units = array_column(app(AgentClient::class)->services(), 'name');
        } catch (AgentException $e) {
            report($e);
            $this->error = __('The host agent is not reachable.');

            return;
        }

        $this->unit = $this->units[0] ?? '';
        $this->load();
    }

    public function load(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);

        if ($this->units === [] || $this->error) {
            return;
        }

        $this->validate([
            'unit' => ['required', 'in:'.implode(',', $this->units)],
            'lines' => ['required', 'integer', 'min:1', 'max:500'],
            'priority' => ['nullable', 'in:0,1,2,3,4,5,6,7'],
            'grep' => ['nullable', 'string', 'max:100'],
        ]);

        try {
            $this->output = app(AgentClient::class)->serviceLogs(
                $this->unit,
                $this->lines,
                $this->priority === '' ? null : (int) $this->priority,
                $this->grep,
            );
            $this->error = null;
        } catch (AgentException $e) {
            report($e);
            $this->output = [];
            $this->error = $e->getCode() === 504
                ? __('Reading the logs timed out. Try fewer lines or a narrower filter.')
                : __('Could not read logs for this service.');
        }
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4" @if ($follow) wire:poll.5s.visible="load" @endif>
    <x-page-header icon="document-text" :title="__('Logs')" />
    <form wire:submit="load" class="flex flex-wrap items-end gap-3">
        <flux:select wire:model="unit" :label="__('Service')" class="max-w-48">
            @foreach ($units as $u)
                <flux:select.option :value="$u">{{ $u }}</flux:select.option>
            @endforeach
        </flux:select>
        <flux:input wire:model="lines" type="number" min="1" max="500" :label="__('Lines')" class="max-w-28" />
        <flux:select wire:model="priority" :label="__('Severity')" class="max-w-44">
            <flux:select.option value="">{{ __('Any') }}</flux:select.option>
            <flux:select.option value="3">{{ __('Errors and worse') }}</flux:select.option>
            <flux:select.option value="4">{{ __('Warnings and worse') }}</flux:select.option>
            <flux:select.option value="6">{{ __('Info and worse') }}</flux:select.option>
        </flux:select>
        <flux:input wire:model="grep" :label="__('Contains')" maxlength="100" class="max-w-xs" />
        <flux:button type="submit" variant="primary">{{ __('Refresh') }}</flux:button>
        <flux:switch wire:model.live="follow" :label="__('Auto-refresh')" />
        @if ($unit)
            <flux:button :href="route('admin.logs.download', ['unit' => $unit, 'priority' => $priority])" icon="arrow-down-tray">{{ __('Download') }}</flux:button>
        @endif
    </form>

    @error('lines') <flux:text class="text-red-600">{{ $message }}</flux:text> @enderror
    @error('grep') <flux:text class="text-red-600">{{ $message }}</flux:text> @enderror

    @if ($error)
        <flux:callout variant="danger" icon="exclamation-triangle" :heading="$error" />
    @endif

    {{-- Log lines are untrusted text: {{ }} escapes them. Never use {!! !!} here. --}}
    <pre class="max-h-[32rem] overflow-auto rounded-xl border border-neutral-200 bg-zinc-950 p-3 text-xs leading-relaxed text-zinc-100 dark:border-neutral-700" data-test="log-output">@forelse ($output as $line){{ $line }}
@empty{{ __('No entries.') }}
@endforelse</pre>
</div>
