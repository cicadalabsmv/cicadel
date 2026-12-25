from django.contrib import admin
from django.shortcuts import render
from django.urls import path

def home(request):
    return render(request, "home.html", {"title": "Application started."})

urlpatterns = [path("", home, name="home"), path("admin/", admin.site.urls)]
