<x-layouts::app :title="__('Dashboard')">
    @php
        $user = auth()->user();
        $admin = $user->isAdmin();
        $hour = (int) now()->format('G');
        $greeting = $hour < 12 ? __('Good morning') : ($hour < 18 ? __('Good afternoon') : __('Good evening'));
        $firstName = str($user->name)->before(' ');
    @endphp

    <div class="mx-auto flex w-full max-w-6xl flex-col gap-6">
        {{-- greeting --}}
        <section class="brand-gradient relative overflow-hidden rounded-3xl p-6 text-white shadow-lg shadow-indigo-500/20 sm:p-8">
            <div class="pointer-events-none absolute -top-20 -right-10 size-72 rounded-full bg-white/15 blur-3xl"></div>
            <div class="pointer-events-none absolute -bottom-24 left-1/3 size-72 rounded-full bg-indigo-950/30 blur-3xl"></div>
            <div class="relative flex flex-col gap-4 sm:flex-row sm:items-end sm:justify-between">
                <div>
                    <p class="text-sm font-medium text-white/75">{{ now()->translatedFormat('l j F') }}</p>
                    <h1 class="mt-1 text-2xl font-semibold tracking-tight sm:text-3xl">{{ $greeting }}, {{ $firstName }}</h1>
                    <p class="mt-1 text-white/80">
                        @if ($admin && ($counts['alerts'] ?? 0) > 0)
                            {{ trans_choice('{1} One alert needs your attention.|[2,*] :n alerts need your attention.', $counts['alerts'], ['n' => $counts['alerts']]) }}
                        @elseif ($admin)
                            {{ __('Everything on the server looks fine.') }}
                        @else
                            {{ __('Here is how your sites are doing.') }}
                        @endif
                    </p>
                </div>
                <div class="flex flex-wrap gap-2">
                    @if ($admin && ($counts['alerts'] ?? 0) > 0)
                        <a href="{{ route('admin.alerts') }}" wire:navigate class="inline-flex items-center gap-2 rounded-xl bg-white px-3.5 py-2 text-sm font-medium text-indigo-700 shadow-sm transition hover:bg-indigo-50">
                            <flux:icon.bell-alert variant="micro" /> {{ __('See alerts') }}
                        </a>
                    @endif
                    <a href="{{ route('sites') }}" wire:navigate class="inline-flex items-center gap-2 rounded-xl bg-white/15 px-3.5 py-2 text-sm font-medium text-white ring-1 ring-white/30 backdrop-blur transition hover:bg-white/25">
                        <flux:icon.globe-alt variant="micro" /> {{ __('My sites') }}
                    </a>
                </div>
            </div>
        </section>

        {{-- counts --}}
        @php
            $tiles = [
                ['globe-alt', 'from-indigo-500 to-violet-500', __('Sites'), $counts['sites'], $admin ? route('admin.domains') : route('sites')],
                ['circle-stack', 'from-sky-500 to-cyan-500', __('Databases'), $counts['databases'], $admin ? route('admin.databases') : route('sites')],
            ];
            if ($admin) {
                $tiles[] = ['users', 'from-emerald-500 to-teal-500', __('Users'), $counts['users'], route('admin.users')];
                $tiles[] = ['bell-alert', $counts['critical'] ? 'from-rose-500 to-red-500' : ($counts['alerts'] ? 'from-amber-500 to-orange-500' : 'from-zinc-400 to-zinc-500'), __('Open alerts'), $counts['alerts'], route('admin.alerts')];
            }
        @endphp
        <section class="grid grid-cols-2 gap-3 sm:gap-4 {{ $admin ? 'lg:grid-cols-4' : 'lg:grid-cols-2' }}" data-test="dashboard-counts">
            @foreach ($tiles as [$icon, $tint, $label, $value, $href])
                <a href="{{ $href }}" wire:navigate class="tile flex items-center gap-3 sm:gap-4">
                    <span class="tile-icon shrink-0 bg-linear-to-br {{ $tint }}"><flux:icon :icon="$icon" class="size-5" /></span>
                    <span class="min-w-0">
                        <span class="block text-2xl font-semibold tabular-nums text-zinc-900 dark:text-white">{{ $value }}</span>
                        <span class="block text-sm leading-tight text-zinc-500 dark:text-zinc-400">{{ $label }}</span>
                    </span>
                </a>
            @endforeach
        </section>

        <div class="grid grid-cols-[minmax(0,1fr)] gap-6 lg:grid-cols-3">
            <div class="flex flex-col gap-6 lg:col-span-2">
                {{-- the server, for admins --}}
                @if ($admin)
                    <section class="tile p-5 sm:p-6">
                        <div class="mb-4 flex items-center justify-between gap-3">
                            <flux:heading size="lg">{{ __('Host overview') }}</flux:heading>
                            <flux:button size="sm" variant="ghost" icon="chart-bar" :href="route('admin.monitoring')" wire:navigate>{{ __('Monitoring') }}</flux:button>
                        </div>

                        @if ($agentError)
                            <flux:callout variant="danger" icon="exclamation-triangle" :heading="$agentError" />
                        @else
                            @php
                                $gb = fn ($b) => number_format($b / 1024 ** 3, 1).' GB';
                                $mb = fn ($kb) => number_format($kb / 1024, 0).' MB';
                                $up = (int) $info['uptime_seconds'];
                                $mem = $info['memory'];
                                $memUsed = $mem['total_kb'] > 0 ? round(100 - $mem['available_kb'] / $mem['total_kb'] * 100) : 0;
                                $load = (float) ($info['load_avg'][0] ?? 0);
                                $loadPct = min(100, round($load / max(1, (int) $info['cpu_count']) * 100));
                                $tone = fn ($p) => $p >= 90 ? 'text-rose-500' : ($p >= 75 ? 'text-amber-500' : 'text-indigo-500 dark:text-indigo-400');
                                $bar = fn ($p) => $p >= 90 ? 'bg-rose-500' : ($p >= 75 ? 'bg-amber-500' : 'bg-linear-to-r from-indigo-500 to-violet-500');
                            @endphp

                            <div class="flex flex-wrap items-center gap-x-6 gap-y-2 text-sm text-zinc-600 dark:text-zinc-400">
                                <span class="flex items-center gap-1.5"><flux:icon.server variant="micro" /> <span class="font-medium text-zinc-900 dark:text-white">{{ $info['hostname'] }}</span></span>
                                <span class="flex min-w-0 items-center gap-1.5"><flux:icon.cpu-chip variant="micro" class="shrink-0" /> {{ $info['os'] }} (kernel {{ $info['kernel'] }})</span>
                                <span class="flex items-center gap-1.5"><flux:icon.clock variant="micro" /> {{ __('up') }} {{ intdiv($up, 86400) }}d {{ intdiv($up % 86400, 3600) }}h {{ intdiv($up % 3600, 60) }}m</span>
                            </div>

                            {{-- gauges: memory and load --}}
                            <div class="mt-5 grid gap-3 sm:grid-cols-2 sm:gap-4">
                                @foreach ([
                                    [__('Memory in use'), $memUsed, $mb($mem['available_kb']).' '.__('available of').' '.$mb($mem['total_kb'])],
                                    [__('Load'), $loadPct, implode(' / ', $info['load_avg']).' · '.trans_choice(':n CPU|:n CPUs', $info['cpu_count'], ['n' => $info['cpu_count']])],
                                ] as [$label, $pct, $detail])
                                    <div class="flex items-center gap-3 rounded-2xl bg-zinc-50 p-3 sm:gap-4 sm:p-4 dark:bg-white/5">
                                        <svg viewBox="0 0 36 36" class="size-14 shrink-0 -rotate-90 sm:size-16" role="img" aria-label="{{ $label }}: {{ $pct }}%">
                                            <circle cx="18" cy="18" r="15.5" fill="none" stroke-width="4" class="stroke-zinc-200 dark:stroke-zinc-700" />
                                            <circle cx="18" cy="18" r="15.5" fill="none" stroke-width="4" stroke-linecap="round" stroke="currentColor"
                                                class="{{ $tone($pct) }}" stroke-dasharray="{{ $pct }} 100" pathLength="100" />
                                        </svg>
                                        <div class="min-w-0">
                                            <div class="text-xl font-semibold tabular-nums text-zinc-900 dark:text-white">{{ $pct }}%</div>
                                            <div class="text-sm font-medium text-zinc-700 dark:text-zinc-300">{{ $label }}</div>
                                            <div class="truncate text-xs text-zinc-500">{{ $detail }}</div>
                                        </div>
                                    </div>
                                @endforeach
                            </div>

                            {{-- disks --}}
                            <div class="mt-5 space-y-3">
                                @foreach ($info['disks'] as $d)
                                    @php
                                        $used = $d['total_bytes'] > 0 ? round(100 - $d['free_bytes'] / $d['total_bytes'] * 100) : 0;
                                    @endphp
                                    <div>
                                        <div class="mb-1 flex flex-wrap items-baseline justify-between gap-x-3 text-sm">
                                            <span class="flex min-w-0 items-center gap-1.5 font-medium break-all text-zinc-700 dark:text-zinc-300"><flux:icon.circle-stack variant="micro" class="shrink-0 text-zinc-400" /> {{ __('Disk') }} {{ $d['mount'] }}</span>
                                            <span class="text-zinc-500 tabular-nums">{{ $gb($d['free_bytes']) }} {{ __('free of') }} {{ $gb($d['total_bytes']) }}</span>
                                        </div>
                                        <div class="h-2.5 overflow-hidden rounded-full bg-zinc-200 dark:bg-zinc-700" role="meter" aria-valuemin="0" aria-valuemax="100" aria-valuenow="{{ $used }}" aria-label="{{ __('Disk') }} {{ $d['mount'] }}">
                                            <div class="h-full rounded-full {{ $bar($used) }}" style="width: {{ $used }}%"></div>
                                        </div>
                                    </div>
                                @endforeach
                            </div>
                        @endif
                    </section>
                @endif

                {{-- the plan, for customers --}}
                @if ($plan)
                    <section class="tile p-5 sm:p-6" data-test="plan-usage">
                        <div class="flex flex-wrap items-baseline justify-between gap-2">
                            <flux:heading size="lg">{{ __('Your plan: :p', ['p' => $plan->name]) }}</flux:heading>
                            <flux:badge size="sm" color="indigo">{{ $plan->name }}</flux:badge>
                        </div>
                        @if ($plan->description)<flux:text class="mt-1">{{ $plan->description }}</flux:text>@endif
                        @if (count($usage) > 0)
                            <div class="mt-4 grid gap-4 sm:grid-cols-2">
                                @foreach ($usage as $what => $u)
                                    @php
                                        $pct = match (true) {
                                            $u['max'] === 0 => 100,
                                            $u['used'] === null => 0,
                                            default => min(100, $u['used'] / $u['max'] * 100),
                                        };
                                        $full = $u['used'] !== null && $u['used'] >= $u['max'];
                                    @endphp
                                    <div class="rounded-2xl bg-zinc-50 p-3 dark:bg-white/5">
                                        <div class="flex items-baseline justify-between gap-2 text-sm">
                                            <span class="font-medium text-zinc-700 dark:text-zinc-300">{{ __(App\Models\Plan::COUNTS[$what]) }}</span>
                                            <span class="tabular-nums text-zinc-600 dark:text-zinc-300">{{ $u['used'] === null ? '?' : $u['used'] }} / {{ $u['max'] }}</span>
                                        </div>
                                        <div class="mt-2 h-2 overflow-hidden rounded-full bg-zinc-200 dark:bg-zinc-700" role="meter" aria-valuemin="0" aria-valuemax="{{ $u['max'] }}" aria-valuenow="{{ $u['used'] ?? 0 }}" aria-label="{{ __(App\Models\Plan::COUNTS[$what]) }}">
                                            <div class="h-full rounded-full {{ $full ? 'bg-amber-500' : 'bg-linear-to-r from-indigo-500 to-violet-500' }}" style="width: {{ $pct }}%"></div>
                                        </div>
                                        @if ($full)
                                            <flux:text size="sm" class="mt-1.5 flex items-center gap-1"><flux:icon.exclamation-circle variant="micro" class="text-amber-500" />{{ __('Limit reached') }}</flux:text>
                                        @endif
                                    </div>
                                @endforeach
                            </div>
                        @else
                            <flux:text class="mt-2">{{ __('Your plan sets no maximums.') }}</flux:text>
                        @endif
                    </section>
                @endif

                {{-- the user's own sites --}}
                <section class="tile p-5 sm:p-6">
                    <div class="mb-3 flex items-center justify-between gap-3">
                        <flux:heading size="lg">{{ __('Your sites') }}</flux:heading>
                        <flux:button size="sm" variant="ghost" icon-trailing="arrow-right" :href="route('sites')" wire:navigate>{{ __('All') }}</flux:button>
                    </div>
                    @forelse ($sites as $site)
                        <a href="{{ route('sites') }}" wire:navigate class="-mx-2 flex items-center gap-3 rounded-xl px-2 py-2.5 transition hover:bg-zinc-50 dark:hover:bg-white/5">
                            <span class="flex size-9 shrink-0 items-center justify-center rounded-lg bg-indigo-50 text-sm font-semibold text-indigo-600 uppercase dark:bg-indigo-500/15 dark:text-indigo-300">{{ mb_substr($site->domain, 0, 1) }}</span>
                            <span class="min-w-0 flex-1">
                                <span class="block truncate font-medium text-zinc-900 dark:text-white">{{ $site->domain }}</span>
                                <span class="block text-xs text-zinc-500">PHP {{ $site->php_version }}</span>
                            </span>
                            @if ($site->https)
                                <flux:icon.lock-closed variant="micro" class="text-emerald-500" />
                            @endif
                            <flux:badge size="sm" :color="$site->status->color()">{{ ucfirst($site->status->value) }}</flux:badge>
                        </a>
                    @empty
                        <div class="flex flex-col items-center gap-2 rounded-2xl border border-dashed border-zinc-300 p-6 text-center dark:border-zinc-700">
                            <flux:icon.globe-alt class="size-8 text-zinc-400" />
                            <flux:text>{{ __('You have no sites yet.') }}</flux:text>
                        </div>
                    @endforelse
                </section>
            </div>

            {{-- quick actions --}}
            <aside class="flex flex-col gap-3">
                <flux:heading size="lg" class="px-1">{{ __('Quick actions') }}</flux:heading>
                @php
                    $actions = [
                        ['folder-open', 'from-amber-400 to-orange-500', __('Files'), __('Browse, edit and upload'), route('files')],
                        ['rocket-launch', 'from-indigo-500 to-violet-500', __('Git deploy'), __('Ship a new version'), route('deploy')],
                        ['archive-box', 'from-emerald-500 to-teal-500', __('Backups'), __('Back up or restore a site'), route('backups')],
                        ['envelope', 'from-sky-500 to-cyan-500', __('Mail'), __('Mailboxes and forwarders'), route('mail')],
                    ];
                    if ($admin) {
                        $actions[] = ['clipboard-document-check', 'from-fuchsia-500 to-pink-500', __('Setup'), __('What is left to do'), route('admin.setup')];
                    }
                @endphp
                <div class="grid gap-3 sm:grid-cols-2 lg:grid-cols-1">
                    @foreach ($actions as [$icon, $tint, $label, $text, $href])
                        <a href="{{ $href }}" wire:navigate class="tile flex items-center gap-3">
                            <span class="tile-icon shrink-0 bg-linear-to-br {{ $tint }}"><flux:icon :icon="$icon" class="size-5" /></span>
                            <span class="min-w-0 flex-1">
                                <span class="block font-medium text-zinc-900 dark:text-white">{{ $label }}</span>
                                <span class="block truncate text-sm text-zinc-500 dark:text-zinc-400">{{ $text }}</span>
                            </span>
                            <flux:icon.chevron-right variant="micro" class="text-zinc-400" />
                        </a>
                    @endforeach
                </div>
            </aside>
        </div>
    </div>
</x-layouts::app>
