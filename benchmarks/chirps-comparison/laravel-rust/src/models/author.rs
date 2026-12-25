use laravel::model::model;
use laravel::time::Timestamp;

#[model]
pub struct Author {
    pub id: i64,
    pub name: String,
    pub username: String,
    pub created_at: Timestamp,
}
