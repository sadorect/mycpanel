<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::create('error_explanations', function (Blueprint $table) {
            $table->id();
            $table->foreignId('user_id')->constrained('users')->cascadeOnDelete();
            $table->foreignId('domain_id')->nullable()->constrained('domains')->nullOnDelete();
            $table->string('source', 16); // log, deploy, alert
            $table->string('title');
            $table->text('input'); // exactly what was sent, after secrets were removed
            $table->json('context');
            $table->unsignedSmallInteger('redacted')->default(0);
            $table->char('hash', 64)->index();
            $table->string('status', 16); // queued, running, done, failed
            $table->string('provider', 16)->nullable();
            $table->string('remote_id', 64)->nullable(); // claude-web job id
            $table->boolean('cached')->default(false); // answered from an earlier explanation of the same text
            $table->json('result')->nullable();
            $table->json('usage')->nullable();
            $table->text('error')->nullable();
            $table->timestamp('finished_at')->nullable();
            $table->timestamps();
            $table->index(['user_id', 'created_at']);
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('error_explanations');
    }
};
