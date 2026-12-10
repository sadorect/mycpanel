@props(['label' => null])
@php
    $perFile = \App\Support\UploadLimit::file();
    $total = \App\Support\UploadLimit::request();
    $fmt = fn ($b) => $b >= PHP_INT_MAX ? '' : \Illuminate\Support\Number::fileSize($b);
@endphp
{{--
    Wraps a Livewire file input: refuses files PHP would silently drop
    (before any byte is sent) and shows progress and upload errors, so an
    upload never just hangs.
--}}
<div x-data="{
        busy: false, progress: 0, error: null,
        perFile: {{ min($perFile, 9007199254740991) }}, total: {{ min($total, 9007199254740991) }},
        check(e) {
            const input = e.target;
            // clearing a refused input fires another change, with no files: keep the message
            if (!input.files || !input.files.length) return;
            this.error = null;
            let sum = 0;
            for (const f of input.files) {
                sum += f.size;
                if (f.size > this.perFile) {
                    this.error = @js(__('“:name” is too big: uploads here are limited to :max per file.', ['max' => $fmt($perFile)])).replace(':name', f.name);
                }
            }
            if (!this.error && sum > this.total) {
                this.error = @js(__('These files are :size together; one upload can be at most :max. Upload fewer at a time.', ['max' => $fmt($total)])).replace(':size', (sum / 1048576).toFixed(1) + ' MB');
            }
            if (this.error) { e.stopImmediatePropagation(); input.value = ''; }
        },
    }"
    x-on:change.capture="check($event)"
    x-on:livewire-upload-start="busy = true; progress = 0; error = null"
    x-on:livewire-upload-progress="progress = $event.detail.progress"
    x-on:livewire-upload-finish="busy = false"
    x-on:livewire-upload-cancel="busy = false"
    x-on:livewire-upload-error="busy = false; error = @js(__('The upload failed (the server refused it). Try again; a file over :max is never accepted.', ['max' => $fmt($perFile)]))"
    {{ $attributes->merge(['class' => 'space-y-2']) }}>
    {{ $slot }}
    <div x-show="busy" x-cloak class="space-y-1" data-test="upload-progress">
        <div class="h-1.5 w-full overflow-hidden rounded bg-zinc-200 dark:bg-zinc-700"><div class="h-full bg-blue-500 transition-all" :style="`width: ${progress}%`"></div></div>
        <div class="text-xs text-zinc-500" x-text="`{{ __('Uploading…') }} ${progress}%`"></div>
    </div>
    <div x-show="error" x-cloak class="text-sm text-red-600 dark:text-red-400" x-text="error" data-test="upload-error"></div>
</div>
