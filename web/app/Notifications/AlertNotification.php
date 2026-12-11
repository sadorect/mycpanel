<?php

namespace App\Notifications;

use App\Models\Alert;
use Illuminate\Notifications\Messages\MailMessage;
use Illuminate\Notifications\Notification;

class AlertNotification extends Notification
{
    /** @param 'raised'|'escalated'|'reminder'|'resolved' $event */
    public function __construct(public Alert $alert, public string $event) {}

    /** @return list<string> */
    public function via(object $notifiable): array
    {
        return ['mail'];
    }

    public function toMail(object $notifiable): MailMessage
    {
        $a = $this->alert;
        $prefix = match ($this->event) {
            'resolved' => __('Resolved'),
            'reminder' => __('Still open'),
            'escalated' => __('Critical'),
            default => $a->severity === Alert::CRITICAL ? __('Critical') : __('Warning'),
        };
        $mail = (new MailMessage)
            ->subject('['.config('app.name').'] '.$prefix.': '.$a->title)
            ->greeting($this->event === 'resolved' ? __('Resolved: :t', ['t' => $a->title]) : $a->title);
        if ($this->event === 'resolved') {
            $mail->line(__('This is no longer a problem (first seen :when).', ['when' => $a->first_seen_at->toDayDateTimeString()]));
        } else {
            $mail->line($a->message)->line(__('First seen :when.', ['when' => $a->first_seen_at->toDayDateTimeString()]));
            if ($this->event === 'reminder') {
                $mail->line(__('You get a reminder every :h hours while it lasts.', ['h' => config('mycpanel.alerts.remind_hours', 24)]));
            }
        }
        if ($a->severity === Alert::CRITICAL && $this->event !== 'resolved') {
            $mail->error();
        }
        $url = $notifiable->isAdmin() ? route('admin.alerts') : ($a->kind === 'certificate' || $a->kind === 'backup' ? route('sites') : route('dashboard'));

        return $mail->action(__('Open the panel'), $url);
    }
}
