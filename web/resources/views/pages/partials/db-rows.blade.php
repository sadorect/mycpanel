{{-- Rows of a query result; a null cell is NULL, long values are cut. --}}
<div class="max-h-[60vh] overflow-auto rounded-lg border border-zinc-200 dark:border-zinc-700">
    <table class="min-w-full text-sm">
        <thead class="sticky top-0 bg-zinc-50 dark:bg-zinc-900">
            <tr>
                @foreach ($cols as $c)
                    <th class="whitespace-nowrap px-3 py-1.5 text-left font-mono text-xs font-medium">{{ $c }}</th>
                @endforeach
            </tr>
        </thead>
        <tbody>
            @foreach ($rows as $r)
                <tr class="border-t border-zinc-100 dark:border-zinc-800">
                    @foreach ($r as $v)
                        @if ($v === null)
                            <td class="px-3 py-1 text-xs italic text-zinc-400">NULL</td>
                        @else
                            <td class="max-w-xs truncate px-3 py-1 font-mono text-xs" title="{{ mb_strlen($v) > 40 ? mb_substr($v, 0, 1000) : '' }}">{{ $v }}</td>
                        @endif
                    @endforeach
                </tr>
            @endforeach
        </tbody>
    </table>
</div>
