<?php

use App\Livewire\Concerns\ExplainsErrors;
use App\Models\Domain;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Attributes\Url;
use Livewire\Component;

/**
 * A site's visitor statistics (worked out by the agent from the access
 * logs: no tracking script, no addresses kept) and its logs.
 */
new #[Title('Logs & statistics')] class extends Component {
    use ExplainsErrors;

    public const LOGS = ['access' => 'Access log', 'error' => 'Error log', 'php-error' => 'PHP errors', 'php-slow' => 'Slow PHP requests'];

    #[Url]
    public string $site = '';

    #[Url]
    public string $tab = 'stats';

    #[Url]
    public int $days = 30;

    public string $file = 'access';
    public int $lines = 200;
    public string $grep = '';
    public ?array $stats = null;
    public ?array $log = null;
    public ?string $error = null;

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
        if (! in_array($this->days, [7, 30, 90], true)) {
            $this->days = 30;
        }
        $this->refresh();
    }

    private function authorizeSite(): void
    {
        abort_unless($this->site !== '' && in_array($this->site, $this->sites(), true), 403);
    }

    public function updated(string $name): void
    {
        if (in_array($name, ['site', 'tab', 'days', 'file', 'lines'], true)) {
            $this->refresh();
        }
    }

    public function search(): void
    {
        $this->refresh();
    }

    public function refresh(): void
    {
        $this->error = null;
        if ($this->site === '') {
            return;
        }
        $this->authorizeSite();
        $this->days = in_array($this->days, [7, 30, 90], true) ? $this->days : 30;
        $this->lines = in_array($this->lines, [100, 200, 500, 1000], true) ? $this->lines : 200;
        if (! array_key_exists($this->file, self::LOGS)) {
            $this->file = 'access';
        }
        try {
            if ($this->tab === 'logs') {
                $this->log = app(AgentClient::class)->siteLog($this->site, $this->file, $this->lines, mb_substr(trim($this->grep), 0, 200));
            } else {
                $this->tab = 'stats';
                $this->stats = app(AgentClient::class)->siteStats($this->site, $this->days);
            }
        } catch (AgentException $e) {
            if (! $e->isPermanent()) {
                report($e);
            }
            $this->error = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
        }
    }

    public static function bytes(int|float $b): string
    {
        $units = ['B', 'KB', 'MB', 'GB', 'TB'];
        $i = 0;
        while ($b >= 1024 && $i < count($units) - 1) {
            $b /= 1024;
            $i++;
        }

        return ($i === 0 ? (string) (int) $b : number_format($b, $b < 10 ? 1 : 0)).' '.$units[$i];
    }

    /** The bars of the visitors chart (SVG units: 600 x 160). */
    public function bars(): array
    {
        $days = $this->stats['days'] ?? [];
        $n = count($days);
        if ($n === 0) {
            return ['bars' => [], 'max' => 0];
        }
        $max = max(1, ...array_map(fn ($d) => $d['visitors'], $days));
        // a round top for the scale
        $step = 10 ** max(0, (int) floor(log10($max)));
        $top = (int) (ceil($max / $step) * $step);
        $slot = 600 / $n;
        $w = max(1, $slot - 2); // 2px gap between bars
        $bars = [];
        foreach ($days as $i => $d) {
            $h = $d['visitors'] / $top * 150;
            // rounded at the top only: the bar stands on the baseline
            $x = $i * $slot + 1;
            $r = min(4, $w / 2, $h);
            $y = 155 - $h;
            $path = sprintf('M%.2f,155 V%.2f Q%.2f,%.2f %.2f,%.2f H%.2f Q%.2f,%.2f %.2f,%.2f V155 Z', $x, $y + $r, $x, $y, $x + $r, $y, $x + $w - $r, $x + $w, $y, $x + $w, $y + $r);
            $bars[] = ['path' => $path, 'x' => $x, 'w' => $w, 'h' => $h, 'y' => 155 - $h, 'slot' => $slot, 'sx' => $i * $slot, 'day' => $d];
        }

        return ['bars' => $bars, 'max' => $top];
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-6">
    <div class="flex flex-wrap items-end justify-between gap-3">
        <flux:heading size="xl">{{ __('Logs & statistics') }}</flux:heading>
        @if (count($this->sites()) > 0)
            <div class="flex flex-wrap items-end gap-3">
                <div class="w-64">
                    <flux:select wire:model.live="site" :label="__('Site')">
                        @foreach ($this->sites() as $s)
                            <flux:select.option value="{{ $s }}">{{ $s }}</flux:select.option>
                        @endforeach
                    </flux:select>
                </div>
            </div>
        @endif
    </div>

    @if ($site === '')
        <flux:callout icon="information-circle">{{ __('You have no sites yet.') }}</flux:callout>
    @else
        <div>
            <flux:radio.group wire:model.live="tab" variant="segmented">
                <flux:radio value="stats" icon="chart-bar" :label="__('Statistics')" />
                <flux:radio value="logs" icon="document-text" :label="__('Logs')" />
            </flux:radio.group>
        </div>

        @if ($error)
            <flux:callout variant="danger" icon="exclamation-triangle">{{ $error }}</flux:callout>
        @endif

        @if ($tab === 'stats' && $stats)
            @php($t = $stats['totals'])
            @php($chart = $this->bars())
            <div class="flex flex-wrap items-center justify-between gap-3">
                <flux:text>{{ __(':from to :to, from the web server\'s logs (no tracking script; addresses are not kept).', ['from' => $stats['from'], 'to' => $stats['to']]) }}</flux:text>
                <flux:radio.group wire:model.live="days" variant="segmented" size="sm">
                    <flux:radio :value="7" :label="__('7 days')" />
                    <flux:radio :value="30" :label="__('30 days')" />
                    <flux:radio :value="90" :label="__('90 days')" />
                </flux:radio.group>
            </div>

            <div class="grid gap-3 sm:grid-cols-2 lg:grid-cols-5" data-test="stat-tiles">
                @foreach ([
                    [__('Visitors'), number_format($t['visitors']), __('per day, added up')],
                    [__('Page views'), number_format($t['pages']), __('by people')],
                    [__('Requests'), number_format($t['requests']), __(':p% by bots', ['p' => $t['requests'] ? round($t['bots'] / $t['requests'] * 100) : 0])],
                    [__('Data sent'), $this::bytes($t['bytes']), ''],
                    [__('Errors'), number_format(($stats['status']['4xx'] ?? 0) + ($stats['status']['5xx'] ?? 0)), __(':n server errors (5xx)', ['n' => number_format($stats['status']['5xx'] ?? 0)])],
                ] as [$label, $value, $note])
                    <div class="rounded-lg border border-zinc-200 p-4 dark:border-zinc-700">
                        <flux:text size="sm">{{ $label }}</flux:text>
                        <div class="text-2xl font-semibold tabular-nums">{{ $value }}</div>
                        @if ($note) <flux:text size="sm">{{ $note }}</flux:text> @endif
                    </div>
                @endforeach
            </div>

            <div class="rounded-lg border border-zinc-200 p-4 dark:border-zinc-700">
                <flux:heading size="lg">{{ __('Visitors per day') }}</flux:heading>
                <div class="relative mt-6">
                    <svg viewBox="0 0 600 175" class="h-48 w-full" preserveAspectRatio="none" role="img" aria-label="{{ __('Visitors per day, :from to :to', ['from' => $stats['from'], 'to' => $stats['to']]) }}">
                        {{-- recessive grid: the top of the scale and the baseline --}}
                        <line x1="0" x2="600" y1="5" y2="5" class="stroke-zinc-200 dark:stroke-zinc-700" stroke-width="1" vector-effect="non-scaling-stroke" />
                        <line x1="0" x2="600" y1="155" y2="155" class="stroke-zinc-300 dark:stroke-zinc-600" stroke-width="1" vector-effect="non-scaling-stroke" />
                        @foreach ($chart['bars'] as $b)
                            <g class="group">
                                @if ($b['h'] > 0)
                                    <path d="{{ $b['path'] }}" class="fill-blue-500 group-hover:fill-blue-600 dark:fill-blue-400 dark:group-hover:fill-blue-300" />
                                @endif
                                {{-- the hover target is the whole day, taller than the bar --}}
                                <rect x="{{ $b['sx'] }}" y="0" width="{{ $b['slot'] }}" height="160" fill="transparent">
                                    <title>{{ $b['day']['date'] }}: {{ trans_choice(':n visitor|:n visitors', $b['day']['visitors'], ['n' => number_format($b['day']['visitors'])]) }}, {{ __(':n page views', ['n' => number_format($b['day']['pages'])]) }}, {{ $this::bytes($b['day']['bytes']) }}</title>
                                </rect>
                            </g>
                        @endforeach
                    </svg>
                    <div class="pointer-events-none absolute -top-4 left-0 text-xs text-zinc-500">{{ number_format($chart['max']) }}</div>
                    <div class="mt-1 flex justify-between text-xs text-zinc-500">
                        <span>{{ $stats['from'] }}</span><span>{{ $stats['to'] }}</span>
                    </div>
                </div>
                <details class="mt-3">
                    <summary class="cursor-pointer text-sm text-zinc-600 dark:text-zinc-400">{{ __('Show as a table') }}</summary>
                    <table class="mt-2 w-full text-sm tabular-nums" data-test="days-table">
                        <thead><tr class="text-left text-zinc-500"><th class="py-1">{{ __('Day') }}</th><th class="text-right">{{ __('Visitors') }}</th><th class="text-right">{{ __('Page views') }}</th><th class="text-right">{{ __('Requests') }}</th><th class="text-right">{{ __('Bots') }}</th><th class="text-right">{{ __('Data sent') }}</th></tr></thead>
                        <tbody>
                            @foreach (array_reverse($stats['days']) as $d)
                                <tr class="border-t border-zinc-100 dark:border-zinc-800"><td class="py-1">{{ $d['date'] }}</td><td class="text-right">{{ number_format($d['visitors']) }}</td><td class="text-right">{{ number_format($d['pages']) }}</td><td class="text-right">{{ number_format($d['requests']) }}</td><td class="text-right">{{ number_format($d['bots']) }}</td><td class="text-right">{{ $this::bytes($d['bytes']) }}</td></tr>
                            @endforeach
                        </tbody>
                    </table>
                </details>
            </div>

            <div class="grid gap-4 lg:grid-cols-3">
                @foreach ([[__('Top pages'), $stats['top_pages'], __('No page views yet.')], [__('Referring sites'), $stats['referrers'], __('No visitors came from other sites.')], [__('Not found (404)'), $stats['not_found'], __('No missing pages.')]] as [$title, $rows, $empty])
                    <div class="rounded-lg border border-zinc-200 p-4 dark:border-zinc-700">
                        <flux:heading>{{ $title }}</flux:heading>
                        @if (count($rows) === 0)
                            <flux:text size="sm" class="mt-2 text-zinc-500">{{ $empty }}</flux:text>
                        @else
                            <ul class="mt-2 text-sm">
                                @foreach ($rows as $r)
                                    <li class="flex items-baseline gap-3 border-t border-zinc-100 py-1 dark:border-zinc-800"><span class="min-w-0 flex-1 truncate font-mono text-xs" title="{{ $r['key'] }}">{{ $r['key'] }}</span><span class="shrink-0 tabular-nums">{{ number_format($r['n']) }}</span></li>
                                @endforeach
                            </ul>
                        @endif
                    </div>
                @endforeach
            </div>
        @endif

        @if ($tab === 'logs')
            <form wire:submit="search" class="flex flex-wrap items-end gap-3">
                <div class="w-56">
                    <flux:select wire:model.live="file" :label="__('Log')">
                        @foreach (self::LOGS as $k => $label)
                            <flux:select.option value="{{ $k }}">{{ __($label) }}</flux:select.option>
                        @endforeach
                    </flux:select>
                </div>
                <div class="w-32">
                    <flux:select wire:model.live="lines" :label="__('Lines')">
                        @foreach ([100, 200, 500, 1000] as $n)
                            <flux:select.option :value="$n">{{ $n }}</flux:select.option>
                        @endforeach
                    </flux:select>
                </div>
                <div class="w-64"><flux:input wire:model="grep" :label="__('Containing')" icon="magnifying-glass" /></div>
                <flux:button type="submit" icon="arrow-path">{{ __('Show') }}</flux:button>
            </form>
            @if ($log)
                @if ($log['partial'])
                    <flux:text size="sm">{{ __('The log is large: only its last 8 MB were searched.') }}</flux:text>
                @endif
                @if (count($log['lines']) === 0)
                    <flux:callout icon="information-circle">{{ $grep !== '' ? __('No line contains that text.') : __('This log is empty.') }}</flux:callout>
                @else
                    <pre class="max-h-[60vh] overflow-auto rounded-lg bg-zinc-950 p-3 text-xs leading-relaxed text-zinc-100" data-test="log-lines">@foreach ($log['lines'] as $l){{ $l }}
@endforeach</pre>
                    <div class="flex flex-wrap items-center justify-between gap-2">
                        <flux:text size="sm">{{ trans_choice('The last :n line.|The last :n lines.', count($log['lines']), ['n' => count($log['lines'])]) }} {{ __('Logs are kept for 14 days.') }}</flux:text>
                        @if ($file !== 'access' && $this->aiEnabled())
                            <flux:button size="sm" icon="sparkles" wire:click="explainError('log', @js($site), @js($file), @js($grep))" data-test="explain-log">{{ __('Explain these errors') }}</flux:button>
                        @endif
                    </div>
                @endif
            @endif
        @endif
    @endif
    @include('partials.explain-modal')
</div>
