<?php

use App\Http\Controllers\ChirpController;
use Illuminate\Support\Facades\Route;

Route::get('/v1/chirps', [ChirpController::class, 'index']);
Route::get('/v1/chirps/{id}', [ChirpController::class, 'show']);
