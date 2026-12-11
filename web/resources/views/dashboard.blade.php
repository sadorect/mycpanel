<x-layouts::app :title="__('Dashboard')">
    <div class="flex h-full w-full flex-1 flex-col gap-4 rounded-xl">
        <div>
            <flux:heading size="xl">{{ __('Welcome, :name', ['name' => auth()->user()->name]) }}</flux:heading>
            <flux:text>{{ __('mycpanel control panel') }}</flux:text>
        </div>

        @if ($plan)
            <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700" data-test="plan-usage">
                <flux:heading size="lg">{{ __('Your plan: :p', ['p' => $plan->name]) }}</flux:heading>
                @if ($plan->description)<flux:text>{{ $plan->description }}</flux:text>@endif
                @if (count($usage) > 0)
                    <div class="mt-3 grid gap-4 sm:grid-cols-2 lg:grid-cols-5">
                        @foreach ($usage as $what => $u)
                            @php
                                $pct = match (true) {
                                    $u['max'] === 0 => 100,
                                    $u['used'] === null => 0,
                                    default => min(100, $u['used'] / $u['max'] * 100),
                                };
                            @endphp
                            <div>
                                <div class="flex items-baseline justify-between gap-2 text-sm">
                                    <span>{{ __(App\Models\Plan::COUNTS[$what]) }}</span>
                                    <span class="tabular-nums text-zinc-600 dark:text-zinc-300">{{ $u['used'] === null ? '?' : $u['used'] }} / {{ $u['max'] }}</span>
                                </div>
                                <div class="mt-1 h-2 overflow-hidden rounded-full bg-zinc-200 dark:bg-zinc-700" role="meter" aria-valuemin="0" aria-valuemax="{{ $u['max'] }}" aria-valuenow="{{ $u['used'] ?? 0 }}" aria-label="{{ __(App\Models\Plan::COUNTS[$what]) }}">
                                    <div class="h-full rounded-full bg-blue-500 dark:bg-blue-400" style="width: {{ $pct }}%"></div>
                                </div>
                                @if ($u['used'] !== null && $u['used'] >= $u['max'])
                                    <flux:text size="sm" class="mt-1 flex items-center gap-1"><flux:icon.exclamation-circle variant="micro" class="text-amber-500" />{{ __('Limit reached') }}</flux:text>
                                @endif
                            </div>
                        @endforeach
                    </div>
                @else
                    <flux:text class="mt-2">{{ __('Your plan sets no maximums.') }}</flux:text>
                @endif
            </div>
        @endif

        @if (auth()->user()->isAdmin())
            <div class="rounded-xl border border-neutral-200 p-4 dark:border-neutral-700">
                <flux:heading size="lg" class="mb-2">{{ __('Host overview') }}</flux:heading>

                @if ($agentError)
                    <flux:callout variant="danger" icon="exclamation-triangle" :heading="$agentError" />
                @else
                    @php
                        $gb = fn ($b) => number_format($b / 1024 ** 3, 1).' GB';
                        $mb = fn ($kb) => number_format($kb / 1024, 0).' MB';
                        $up = (int) $info['uptime_seconds'];
                    @endphp
                    <dl class="grid grid-cols-[10rem_1fr] gap-y-2 text-sm">
                        <dt class="text-zinc-500">{{ __('Hostname') }}</dt><dd>{{ $info['hostname'] }}</dd>
                        <dt class="text-zinc-500">{{ __('OS') }}</dt><dd>{{ $info['os'] }} (kernel {{ $info['kernel'] }})</dd>
                        <dt class="text-zinc-500">{{ __('CPUs') }}</dt><dd>{{ $info['cpu_count'] }}</dd>
                        <dt class="text-zinc-500">{{ __('Uptime') }}</dt><dd>{{ intdiv($up, 86400) }}d {{ intdiv($up % 86400, 3600) }}h {{ intdiv($up % 3600, 60) }}m</dd>
                        <dt class="text-zinc-500">{{ __('Load (1/5/15)') }}</dt><dd>{{ implode(' / ', $info['load_avg']) }}</dd>
                        <dt class="text-zinc-500">{{ __('Memory') }}</dt><dd>{{ $mb($info['memory']['available_kb']) }} {{ __('available of') }} {{ $mb($info['memory']['total_kb']) }}</dd>
                        @foreach ($info['disks'] as $d)
                            <dt class="text-zinc-500">{{ __('Disk') }} {{ $d['mount'] }}</dt><dd>{{ $gb($d['free_bytes']) }} {{ __('free of') }} {{ $gb($d['total_bytes']) }}</dd>
                        @endforeach
                    </dl>
                @endif
            </div>
        @endif
    </div>
</x-layouts::app>
