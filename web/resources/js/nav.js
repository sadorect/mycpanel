// The main menu stays in the page while the pages beside it change (@persist
// in layouts/app/sidebar), so its scroll position and open sections are kept.
// The server says what else changed in #nav-state: the page, the open alerts.

const setOpen = (section, open) => {
    section.querySelector('[data-nav-toggle]').setAttribute('aria-expanded', open ? 'true' : 'false');
    section.querySelector('[id^="nav-"]').hidden = !open;
};

document.addEventListener('click', (e) => {
    const toggle = e.target.closest?.('[data-nav-toggle]');
    if (toggle) {
        setOpen(toggle.closest('[data-nav-section]'), toggle.getAttribute('aria-expanded') !== 'true');
    }
});

const sync = () => {
    const nav = document.querySelector('[data-nav]');
    const state = document.getElementById('nav-state')?.dataset;
    if (!nav || !state) {
        return;
    }

    let current = null;
    nav.querySelectorAll('[data-nav-item]').forEach((item) => {
        const on = item.dataset.navItem === state.current;
        item.toggleAttribute('data-current', on);
        on ? item.setAttribute('aria-current', 'page') : item.removeAttribute('aria-current');
        current = on ? item : current;
    });

    nav.querySelectorAll('[data-nav-alerts]').forEach((badge) => {
        badge.textContent = state.alerts;
        badge.dataset.critical = state.critical;
        badge.hidden = state.alerts === '0';
    });

    // the section in use opens and the others close; pages outside the sections leave them as they are
    const section = current?.closest('[data-nav-section]');
    if (section) {
        nav.querySelectorAll('[data-nav-section]').forEach((s) => setOpen(s, s === section));
    }
    // after Livewire has put the scroll position back
    requestAnimationFrame(() => current?.scrollIntoView({ block: 'nearest' }));
};

document.addEventListener('livewire:navigated', sync);
