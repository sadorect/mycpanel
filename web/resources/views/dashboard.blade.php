<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="utf-8">
    <meta name="viewport" content="width=device-width, initial-scale=1">
    <title>mycpanel</title>
    <style>
        body{font-family:system-ui,sans-serif;margin:2rem auto;max-width:48rem;padding:0 1rem;color:#1a1a1a}
        h1{margin-bottom:.25rem}
        table{border-collapse:collapse;width:100%;margin:1rem 0}
        th,td{text-align:left;padding:.4rem .6rem;border-bottom:1px solid #ddd}
        th{width:11rem;color:#555;font-weight:600}
        .err{background:#fde8e8;border:1px solid #f5b5b5;padding:.75rem 1rem;border-radius:6px}
    </style>
</head>
<body>
<h1>mycpanel</h1>
<p>Host overview</p>

@if ($error)
    <div class="err" role="alert">{{ $error }}</div>
@else
    @php
        $gb = fn ($b) => number_format($b / 1024 ** 3, 1).' GB';
        $mb = fn ($kb) => number_format($kb / 1024, 0).' MB';
        $up = (int) $info['uptime_seconds'];
    @endphp
    <table>
        <tr><th>Hostname</th><td>{{ $info['hostname'] }}</td></tr>
        <tr><th>OS</th><td>{{ $info['os'] }} (kernel {{ $info['kernel'] }})</td></tr>
        <tr><th>CPUs</th><td>{{ $info['cpu_count'] }}</td></tr>
        <tr><th>Uptime</th><td>{{ intdiv($up, 86400) }}d {{ intdiv($up % 86400, 3600) }}h {{ intdiv($up % 3600, 60) }}m</td></tr>
        <tr><th>Load (1/5/15)</th><td>{{ implode(' / ', $info['load_avg']) }}</td></tr>
        <tr><th>Memory</th><td>{{ $mb($info['memory']['available_kb']) }} available of {{ $mb($info['memory']['total_kb']) }}</td></tr>
        @foreach ($info['disks'] as $d)
            <tr><th>Disk {{ $d['mount'] }}</th><td>{{ $gb($d['free_bytes']) }} free of {{ $gb($d['total_bytes']) }}</td></tr>
        @endforeach
    </table>
@endif
</body>
</html>
