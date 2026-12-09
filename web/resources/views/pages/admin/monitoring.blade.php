<?php

use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Auth;
use Livewire\Attributes\Title;
use Livewire\Component;

new #[Title('Monitoring')] class extends Component {
    private const SORTS = ['cpu', 'mem', 'pid', 'name'];
    private const HISTORY = 40;

    public string $sort = 'cpu';

    public array $metrics = [];
    public array $procs = [];
    public array $services = [];
    public array $cpuHistory = [];
    /** @var array<string, array{rx: float, tx: float}> bytes/second per interface */
    public array $netRates = [];
    /** Previous counters, to turn cumulative byte counts into rates. */
    public array $prevNet = [];
    public ?string $prevAt = null;
    public ?string $error = null;

    public function mount(): void
    {
        $this->refresh();
    }

    public function updatedSort(): void
    {
        $this->refresh();
    }

    public function refresh(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);

        // $sort is client-tamperable Livewire state: never forward it unchecked.
        if (! in_array($this->sort, self::SORTS, true)) {
            $this->sort = 'cpu';
        }

        $agent = app(AgentClient::class);

        try {
            $m = $agent->metrics();
            $this->procs = $agent->processes($this->sort, 15);
            $this->services = $agent->services();
        } catch (AgentException $e) {
            report($e);
            $this->error = __('The host agent is not reachable.');

            return;
        }

        $this->error = null;
        $this->metrics = $m;
        $this->cpuHistory = array_slice([...$this->cpuHistory, (float) $m['cpu_percent']], -self::HISTORY);
        $this->updateNetworkRates($m);
    }

    private function updateNetworkRates(array $m): void
    {
        $now = Carbon::parse($m['time']);
        $seconds = $this->prevAt ? $now->floatDiffInSeconds(Carbon::parse($this->prevAt), true) : 0;

        $current = [];
        $rates = [];
        foreach ($m['network'] as $nic) {
            $current[$nic['name']] = ['rx' => $nic['rx_bytes'], 'tx' => $nic['tx_bytes']];
            $prev = $this->prevNet[$nic['name']] ?? null;
            // A counter that went backwards means the interface was reset: show 0, not a negative rate.
            $rates[$nic['name']] = ($prev && $seconds > 0)
                ? [
                    'rx' => max(0, ($nic['rx_bytes'] - $prev['rx']) / $seconds),
                    'tx' => max(0, ($nic['tx_bytes'] - $prev['tx']) / $seconds),
                ]
                : ['rx' => 0, 'tx' => 0];
        }

        $this->prevNet = $current;
        $this->prevAt = $m['time'];
        $this->netRates = $rates;
    }
};
?>

<div class="flex h-full w-full flex-1 flex-col gap-4" wire:poll.3s.visible="refresh">
    @if ($error)
        <flux:callout variant="danger" icon="exclamation-triangle" :heading="$error" />
    @endif

    @if ($metrics)
        @php
            $memTotal = max(1, $metrics['memory']['total_kb']);
            $memUsed = $memTotal - $metrics['memory']['available_kb'];
            $memPct = round($memUsed / $memTotal * 100, 1);
            $up = (int) $metrics['uptime_seconds'];
            $fmtMb = fn ($kb) => number_format($kb / 1024, 0).' MB';
            $fmtRate = function ($bps) {
                foreach (['B/s', 'KB/s', 'MB/s', 'GB/s'] as $i => $u) {
                    if ($bps < 1024 ** ($i + 1) || $i === 3) return number_format($bps / (1024 ** $i), $i ? 1 : 0).' '.$u;
                }
            };
            $n = count($cpuHistory);
            $points = collect($cpuHistory)->map(fn ($v, $i) => round($n > 1 ? $i * 200 / ($n - 1) : 0, 1).','.round(40 - min(100, max(0, $v)) / 100 * 40, 1))->implode(' ');
        @endphp

        <div class="grid gap-4 md:grid-cols-4">
            <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
                <flux:text size="sm">{{ __('CPU') }}</flux:text>
                <div class="text-2xl font-semibold" data-test="cpu">{{ number_format($metrics['cpu_percent'], 1) }}%</div>
                <svg viewBox="0 0 200 40" class="mt-2 h-10 w-full text-blue-500" role="img" aria-label="{{ __('CPU history') }}" preserveAspectRatio="none">
                    @if ($n > 1)<polyline fill="none" stroke="currentColor" stroke-width="1.5" points="{{ $points }}" />@endif
                </svg>
            </div>
            <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
                <flux:text size="sm">{{ __('Memory') }}</flux:text>
                <div class="text-2xl font-semibold" data-test="mem">{{ $memPct }}%</div>
                <flux:text size="sm">{{ $fmtMb($memUsed) }} / {{ $fmtMb($memTotal) }}</flux:text>
            </div>
            <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
                <flux:text size="sm">{{ __('Load (1/5/15) · :n CPUs', ['n' => $metrics['cpu_count']]) }}</flux:text>
                <div class="text-2xl font-semibold" data-test="load">{{ implode(' / ', $metrics['load_avg']) }}</div>
            </div>
            <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
                <flux:text size="sm">{{ __('Uptime') }}</flux:text>
                <div class="text-2xl font-semibold">{{ intdiv($up, 86400) }}d {{ intdiv($up % 86400, 3600) }}h {{ intdiv($up % 3600, 60) }}m</div>
            </div>
        </div>

        <div class="grid gap-4 md:grid-cols-2">
            <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
                <flux:heading size="lg" class="mb-2">{{ __('Network') }}</flux:heading>
                <table class="w-full text-sm">
                    <thead><tr class="text-left text-zinc-500"><th>{{ __('Interface') }}</th><th>{{ __('Down') }}</th><th>{{ __('Up') }}</th></tr></thead>
                    <tbody>
                    @foreach ($netRates as $name => $r)
                        <tr data-test="nic"><td>{{ $name }}</td><td>{{ $fmtRate($r['rx']) }}</td><td>{{ $fmtRate($r['tx']) }}</td></tr>
                    @endforeach
                    </tbody>
                </table>
            </div>
            <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
                <flux:heading size="lg" class="mb-2">{{ __('Services') }}</flux:heading>
                <div class="flex flex-wrap gap-2">
                    @foreach ($services as $svc)
                        <flux:badge size="sm" :color="$svc['active'] === 'active' ? 'green' : ($svc['active'] === 'failed' ? 'red' : 'zinc')" data-test="service">
                            {{ $svc['name'] }}: {{ $svc['active'] }}
                        </flux:badge>
                    @endforeach
                </div>
            </div>
        </div>

        <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
            <div class="mb-2 flex items-center justify-between">
                <flux:heading size="lg">{{ __('Top processes') }}</flux:heading>
                <flux:select wire:model.live="sort" class="max-w-40" :aria-label="__('Sort processes by')">
                    <flux:select.option value="cpu">{{ __('CPU') }}</flux:select.option>
                    <flux:select.option value="mem">{{ __('Memory') }}</flux:select.option>
                    <flux:select.option value="pid">{{ __('PID') }}</flux:select.option>
                    <flux:select.option value="name">{{ __('Name') }}</flux:select.option>
                </flux:select>
            </div>
            <table class="w-full text-sm">
                <thead><tr class="text-left text-zinc-500"><th>PID</th><th>{{ __('Name') }}</th><th>{{ __('UID') }}</th><th>{{ __('State') }}</th><th>{{ __('Threads') }}</th><th>{{ __('CPU %') }}</th><th>{{ __('Memory') }}</th></tr></thead>
                <tbody>
                @foreach ($procs as $p)
                    <tr data-test="proc"><td>{{ $p['pid'] }}</td><td>{{ $p['name'] }}</td><td>{{ $p['uid'] }}</td><td>{{ $p['state'] }}</td><td>{{ $p['threads'] }}</td><td>{{ number_format($p['cpu_percent'], 1) }}</td><td>{{ $fmtMb($p['rss_kb']) }}</td></tr>
                @endforeach
                </tbody>
            </table>
        </div>
    @endif
</div>
