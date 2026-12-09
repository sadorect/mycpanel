@if (config('mycpanel.captcha.enabled'))
    <flux:input
        name="captcha"
        :label="__('Security check: what is :question?', ['question' => \App\Support\MathCaptcha::challenge()])"
        type="text"
        inputmode="numeric"
        required
        autocomplete="off"
    />
@endif
