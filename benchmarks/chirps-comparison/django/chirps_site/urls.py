from django.urls import path

from chirps import views

urlpatterns = [
    path("api/v1/chirps/", views.chirp_list, name="chirp-list"),
    path("api/v1/chirps/<int:chirp_id>/", views.chirp_detail, name="chirp-detail"),
]

handler404 = "chirps.views.not_found_handler"
