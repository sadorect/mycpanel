{{-- One account's usage against its limits: $account from the agent's /v1/limits. --}}
<div class="grid grid-cols-2 gap-3 sm:grid-cols-4" data-test="usage-{{ $account['user'] }}">
    @foreach (\App\Support\ResourceUsage::rows($account) as $r)
        <div>
            <div class="flex items-baseline justify-between text-xs text-zinc-500">
                <span>{{ $r['label'] }}</span>
                <span>{{ $r['limit'] }}</span>
            </div>
            <div class="text-sm font-medium" data-test="usage-{{ $r['key'] }}">{{ $r['used'] }}</div>
            @if ($r['percent'] !== null)
                <div class="mt-1 h-1.5 w-full rounded bg-zinc-200 dark:bg-zinc-700">
                    <div @class(['h-1.5 rounded', 'bg-green-500' => $r['color'] === 'green', 'bg-amber-500' => $r['color'] === 'amber', 'bg-red-500' => $r['color'] === 'red']) style="width: {{ $r['percent'] }}%"></div>
                </div>
            @endif
        </div>
    @endforeach
</div>
@if ($note = \App\Support\ResourceUsage::diskNote($account))
    <flux:text size="sm" class="mt-1 text-zinc-500">{{ $note }}</flux:text>
@endif
