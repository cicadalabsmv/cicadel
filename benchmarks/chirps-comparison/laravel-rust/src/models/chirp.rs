use laravel::model::{BelongsTo, model};
use laravel::time::Timestamp;

use crate::models::Author;

#[model]
pub struct Chirp {
    pub id: i64,
    pub author_id: i64,
    pub body: String,
    pub created_at: Timestamp,
    pub updated_at: Timestamp,

    #[belongs_to]
    pub author: BelongsTo<Author>,
}
