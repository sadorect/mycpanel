<?php

use App\Audit\AuditLogger;
use App\Console\Commands\BroadcastMonitoring;
use App\Services\Agent\AgentClient;
use App\Services\Agent\AgentException;
use Flux\Flux;
use Illuminate\Support\Carbon;
use Illuminate\Support\Facades\Cache;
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

    /** Samples arrive over Reverb (else the page polls every 3 s). */
    public bool $live = false;
    public ?string $liveNote = null;
    /** When this page last received a pushed sample (unix time). */
    public int $lastPush = 0;

    // service action dialog
    public ?string $svcName = null;
    public ?string $svcAction = null;
    public ?array $svcPreview = null;
    public string $svcConfirm = '';
    public ?string $svcError = null;

    public function mount(): void
    {
        $this->live = config('broadcasting.default') === 'reverb';
        $this->refresh();
        $this->heartbeat();
    }

    protected function getListeners(): array
    {
        return $this->live ? ['echo-private:monitoring,.snapshot' => 'onSnapshot'] : [];
    }

    /**
     * Tells the publisher someone is watching. If this page has not
     * received a push for a while (publisher or Reverb down, WebSocket
     * blocked), it fetches directly so it never goes stale.
     */
    public function heartbeat(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
        Cache::put(BroadcastMonitoring::WATCH_KEY, true, 30);
        if (! $this->live) {
            return;
        }
        if (now()->getTimestamp() - $this->lastPush > 9) {
            $publishing = now()->getTimestamp() - (int) Cache::get(BroadcastMonitoring::LAST_KEY, 0) <= 9;
            $this->liveNote = $publishing
                ? __('Live updates are not reaching this browser (WebSocket blocked?); refreshing every 10 s instead.')
                : __('Live updates are not being published (is mycpanel:broadcast-monitoring running?); refreshing every 10 s instead.');
            $this->refresh();
        }
    }

    public function onSnapshot(array $payload): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
        $procs = $payload['processes'] ?? [];
        if ($this->sort !== 'cpu') {
            try {
                $procs = app(AgentClient::class)->processes(in_array($this->sort, self::SORTS, true) ? $this->sort : 'cpu', 15);
            } catch (AgentException $e) {
                report($e);
            }
        }
        $this->liveNote = null;
        $this->lastPush = now()->getTimestamp();
        $this->apply($payload['metrics'] ?? [], $procs, $payload['services'] ?? []);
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
            $procs = $agent->processes($this->sort, 15);
            $services = $agent->serviceDetails();
        } catch (AgentException $e) {
            report($e);
            $this->error = __('The host agent is not reachable.');

            return;
        }
        $this->apply($m, $procs, $services);
    }

    private function apply(array $m, array $procs, array $services): void
    {
        if (! isset($m['cpu_percent'])) {
            return;
        }
        $this->error = null;
        $this->procs = $procs;
        $this->services = $services;
        $this->metrics = $m;
        $this->cpuHistory = array_slice([...$this->cpuHistory, (float) $m['cpu_percent']], -self::HISTORY);
        $this->updateNetworkRates($m);
    }

    public function previewService(string $name, string $action): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
        abort_unless(in_array($action, ['start', 'stop', 'restart', 'reload'], true), 422);
        $this->reset('svcPreview', 'svcError', 'svcConfirm');
        $this->svcName = $name;
        $this->svcAction = $action;
        try {
            $this->svcPreview = app(AgentClient::class)->serviceAction($name, $action, dryRun: true);
        } catch (AgentException $e) {
            report($e);
            $this->svcError = $e->isPermanent() ? $e->detail() : __('The host agent is not reachable.');
        }
        Flux::modal('service-action')->show();
    }

    /** Stopping a critical unit (web server, PHP, databases) needs its name typed. */
    public function needsTypedName(): bool
    {
        $svc = collect($this->services)->firstWhere('name', $this->svcName);

        return $this->svcAction === 'stop' && ($svc['policy']['critical'] ?? true);
    }

    public function applyService(): void
    {
        abort_unless(Auth::user()?->isAdmin(), 403);
        abort_unless($this->svcName && $this->svcAction && $this->svcPreview, 422);
        $this->resetErrorBag();
        if ($this->needsTypedName() && $this->svcConfirm !== $this->svcName) {
            $this->addError('svcConfirm', __('Type :name to confirm.', ['name' => $this->svcName]));

            return;
        }
        $this->svcError = null;
        try {
            $res = app(AgentClient::class)->serviceAction($this->svcName, $this->svcAction);
        } catch (AgentException $e) {
            report($e);
            $this->svcError = $e->getCode() > 0 && $e->getCode() !== 503 ? $e->detail() : __('The host agent is not reachable.');
            AuditLogger::record('service.action_failed', null, ['unit' => $this->svcName, 'action' => $this->svcAction, 'error' => mb_substr($e->detail(), 0, 255)]);

            return;
        }
        AuditLogger::record('service.action', null, ['unit' => $this->svcName, 'action' => $this->svcAction, 'state' => $res['active'] ?? null]);
        Flux::modal('service-action')->close();
        Flux::toast(variant: 'success', text: __(':unit: :action done (now :state).', ['unit' => $this->svcName, 'action' => $this->svcAction, 'state' => $res['active'] ?? '?']));
        $this->reset('svcName', 'svcAction', 'svcPreview', 'svcConfirm');
        $this->refresh();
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

<div class="flex h-full w-full flex-1 flex-col gap-4" @if ($live) wire:poll.10s="heartbeat" @else wire:poll.3s.visible="refresh" @endif>
    <x-page-header icon="chart-bar" :title="__('Monitoring')" />
    @if ($error)
        <flux:callout variant="danger" icon="exclamation-triangle" :heading="$error" />
    @endif
    @if ($liveNote)
        <flux:callout variant="warning" icon="signal-slash">{{ $liveNote }}</flux:callout>
    @endif
    <flux:text size="sm" data-test="live-mode">{{ $live ? __('Live (pushed every few seconds)') : __('Refreshing every 3 s') }}</flux:text>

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

        <div class="grid gap-4">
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
        </div>

        <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
            <flux:heading size="lg" class="mb-2">{{ __('Services') }}</flux:heading>
            <table class="w-full text-sm">
                <thead><tr class="text-left text-zinc-500"><th>{{ __('Unit') }}</th><th>{{ __('State') }}</th><th>{{ __('Since') }}</th><th>{{ __('Memory') }}</th><th>{{ __('Boot') }}</th><th></th></tr></thead>
                <tbody>
                @foreach ($services as $svc)
                    <tr data-test="service" class="border-t border-neutral-100 dark:border-neutral-800">
                        <td class="py-1 font-mono">{{ $svc['name'] }}</td>
                        <td><flux:badge size="sm" :color="$svc['active'] === 'active' ? 'green' : ($svc['active'] === 'failed' ? 'red' : 'zinc')">{{ $svc['active'] }}{{ ! empty($svc['sub']) && $svc['sub'] !== 'running' ? ' ('.$svc['sub'].')' : '' }}</flux:badge></td>
                        <td>{{ ! empty($svc['since']) && $svc['active'] === 'active' && ! str_starts_with($svc['since'], '0001') ? Carbon::parse($svc['since'])->diffForHumans(short: true) : '—' }}</td>
                        <td>{{ ! empty($svc['memory_bytes']) ? $fmtMb($svc['memory_bytes'] / 1024) : '—' }}</td>
                        <td>{{ $svc['enabled'] ?? '' }}</td>
                        <td class="text-end">
                            @foreach ($svc['policy']['actions'] ?? [] as $act)
                                @if (($act === 'start') === ($svc['active'] !== 'active') || ($act !== 'start' && $svc['active'] === 'active'))
                                    <flux:button size="xs" :variant="$act === 'stop' ? 'danger' : 'ghost'" wire:click="previewService('{{ $svc['name'] }}', '{{ $act }}')">{{ __(ucfirst($act)) }}</flux:button>
                                @endif
                            @endforeach
                            @if (! empty($svc['policy']['note']))
                                <flux:tooltip :content="$svc['policy']['note']"><flux:icon.information-circle class="inline size-4 text-zinc-400" /></flux:tooltip>
                            @endif
                        </td>
                    </tr>
                @endforeach
                </tbody>
            </table>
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

    <flux:modal name="service-action" class="max-w-xl">
        <div class="space-y-4">
            <flux:heading size="lg">{{ __(':action :unit', ['action' => ucfirst((string) $svcAction), 'unit' => $svcName]) }}</flux:heading>
            @if ($svcPreview)
                <ol class="list-decimal space-y-1 ps-6 text-sm" data-test="service-preview">
                    @foreach ($svcPreview['steps'] ?? [] as $step)
                        <li>{{ $step }}</li>
                    @endforeach
                </ol>
                @foreach ($svcPreview['impact'] ?? [] as $i)
                    <flux:callout variant="warning" icon="exclamation-triangle">{{ $i }}</flux:callout>
                @endforeach
                @if ($this->needsTypedName())
                    <flux:input wire:model="svcConfirm" :label="__('Type :name to confirm', ['name' => $svcName])" autocomplete="off" />
                @endif
            @endif
            @if ($svcError)
                <flux:callout variant="danger" icon="exclamation-triangle"><pre class="max-h-72 overflow-auto whitespace-pre-wrap text-xs">{{ $svcError }}</pre></flux:callout>
            @endif
            <div class="flex justify-end gap-2">
                <flux:modal.close><flux:button variant="ghost">{{ __('Cancel') }}</flux:button></flux:modal.close>
                @if ($svcPreview)
                    <flux:button wire:click="applyService" :variant="$svcAction === 'stop' ? 'danger' : 'primary'">{{ __(ucfirst((string) $svcAction)) }}</flux:button>
                @endif
            </div>
        </div>
    </flux:modal>
</div>
