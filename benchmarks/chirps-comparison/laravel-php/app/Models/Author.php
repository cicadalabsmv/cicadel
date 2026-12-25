<?php

namespace App\Models;

use Illuminate\Database\Eloquent\Model;
use Illuminate\Database\Eloquent\Relations\HasMany;

class Author extends Model
{
    protected $table = 'authors';

    protected $dateFormat = 'Y-m-d H:i:sO';

    public $timestamps = false;

    protected $fillable = [
        'name',
        'username',
        'created_at',
    ];

    protected function casts(): array
    {
        return [
            'id' => 'integer',
            'created_at' => 'datetime',
        ];
    }

    public function chirps(): HasMany
    {
        return $this->hasMany(Chirp::class, 'author_id');
    }
}
