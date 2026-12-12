<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        // settings admins change in the panel (values encrypted: some are secrets)
        Schema::create('panel_settings', function (Blueprint $table) {
            $table->string('key', 64)->primary();
            $table->text('value');
            $table->timestamps();
        });
        Schema::table('users', function (Blueprint $table) {
            // set once the person connected the panel's Telegram bot
            $table->string('telegram_chat_id', 32)->nullable();
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('panel_settings');
        Schema::table('users', fn (Blueprint $table) => $table->dropColumn('telegram_chat_id'));
    }
};
