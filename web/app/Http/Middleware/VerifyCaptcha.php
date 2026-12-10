<?php

namespace App\Http\Middleware;

use App\Audit\AuditLogger;
use App\Support\MathCaptcha;
use Closure;
use Illuminate\Http\Request;
use Illuminate\Validation\ValidationException;
use Symfony\Component\HttpFoundation\Response;

class VerifyCaptcha
{
    public function handle(Request $request, Closure $next): Response
    {
        if (config('mycpanel.captcha.enabled')
            && $request->isMethod('post')
            && $request->is(...config('mycpanel.captcha.paths'))
            && ! MathCaptcha::verify($request->input('captcha'))) {
            AuditLogger::record('auth.captcha_failed', metadata: [
                'path' => $request->path(),
                'email' => is_string($request->input('email')) ? $request->input('email') : null,
            ]);

            throw ValidationException::withMessages([
                'captcha' => __('Incorrect answer to the security question.'),
            ]);
        }

        return $next($request);
    }
}
