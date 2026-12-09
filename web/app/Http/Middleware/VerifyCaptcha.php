<?php

namespace App\Http\Middleware;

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
            throw ValidationException::withMessages([
                'captcha' => __('Incorrect answer to the security question.'),
            ]);
        }

        return $next($request);
    }
}
