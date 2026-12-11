<?php

use Illuminate\Database\Migrations\Migration;
use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;

return new class extends Migration
{
    public function up(): void
    {
        // System accounts whose last site was deleted while their files
        // were kept: still on the server, still the customer's.
        Schema::create('kept_accounts', function (Blueprint $table) {
            $table->id();
            $table->string('system_user', 32)->unique();
            // an owner with kept accounts cannot be deleted
            $table->foreignId('owner_id')->constrained('users')->restrictOnDelete();
            $table->string('status', 16)->default('kept'); // kept, deleting
            $table->text('last_error')->nullable();
            $table->timestamps();
        });
    }

    public function down(): void
    {
        Schema::dropIfExists('kept_accounts');
    }
};
