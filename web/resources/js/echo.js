import Echo from 'laravel-echo';
import Pusher from 'pusher-js';

// Live updates (monitoring) come over Laravel Reverb when it is configured;
// without a key the pages fall back to polling. The key and address come
// from the page (<meta name="reverb">), not the build, so one build of the
// assets works on every server: by default the browser connects to the
// address it loaded the panel from, whose web server passes /app to Reverb.
const meta = document.querySelector('meta[name="reverb"]');
const cfg = meta ? JSON.parse(meta.content) : null;

if (cfg?.key) {
    const tls = (cfg.scheme ?? window.location.protocol.replace(':', '')) === 'https';
    const port = Number(cfg.port ?? (window.location.port || (tls ? 443 : 80)));
    window.Pusher = Pusher;
    window.Echo = new Echo({
        broadcaster: 'reverb',
        key: cfg.key,
        wsHost: cfg.host ?? window.location.hostname,
        wsPort: port,
        wssPort: port,
        forceTLS: tls,
        enabledTransports: ['ws', 'wss'],
    });
}
