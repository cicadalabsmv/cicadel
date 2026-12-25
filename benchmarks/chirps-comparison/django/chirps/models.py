from django.db import models


class Author(models.Model):
    id = models.BigAutoField(primary_key=True)
    name = models.TextField()
    username = models.TextField(unique=True)
    created_at = models.DateTimeField()

    class Meta:
        managed = False
        db_table = "authors"


class Chirp(models.Model):
    id = models.BigAutoField(primary_key=True)
    author = models.ForeignKey(
        Author,
        on_delete=models.CASCADE,
        db_column="author_id",
        related_name="chirps",
    )
    body = models.TextField()
    created_at = models.DateTimeField()
    updated_at = models.DateTimeField()

    class Meta:
        managed = False
        db_table = "chirps"
