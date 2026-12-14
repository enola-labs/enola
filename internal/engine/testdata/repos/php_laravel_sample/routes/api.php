<?php

use App\Http\Controllers\ProfileController;
use App\Http\Controllers\UserController;
use Illuminate\Support\Facades\Route;

Route::prefix('api')->group(function () {
    Route::get('/users', [UserController::class, 'index'])->name('users.index');
    Route::post('/users', [UserController::class, 'store']);
    Route::resource('photos', PhotoController::class);
    Route::get('/profiles/{id}', ProfileController::class);
});

Route::group(['as' => 'passport.', 'prefix' => 'oauth'], function () {
    Route::get('/authorize', 'AuthorizeController@show')->name('authorizations.authorize');
    Route::post('/authorize', 'AuthorizeController@approve');
});
Route::name('admin.')->group(function () {
    Route::get('/dash', 'DashController@index')->name('dash');
});
Route::as('reports.')->group(function () {
    Route::get('/sales', 'SalesController@index')->name('sales');
});
Route::name('outer.')->group(function () {
    Route::group(['as' => 'inner.'], function () {
        Route::get('/x', 'XController@index')->name('x');
    });
});
