<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        Schema::create('hosted_databases', function (Blueprint $table) {
            $table->id();
            $table->string('engine', 16);              // mysql | postgresql
            $table->string('name', 32);                // also the login name; <system_user>_<suffix>
            $table->foreignId('owner_id')->nullable()->constrained('users')->nullOnDelete();
            $table->string('system_user', 16);
            $table->string('status', 16)->default('active');
            $table->text('last_error')->nullable();
            $table->timestamps();
            $table->unique(['engine', 'name']);
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('hosted_databases');
    }
};
