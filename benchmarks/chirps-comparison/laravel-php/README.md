# Laravel PHP fixture for the Cicadel Chirps benchmark

This application provides the PHP comparison for the
[Cicadel Chirps benchmark](../README.md). The benchmark runner uses
`start.sh` to launch the application with Octane or PHP-FPM.

Follow the parent guide for dependencies and database preparation. To run
only the Octane configuration from `benchmarks/chirps-comparison/`, use

```sh
ONLY=laravel_php_octane_offset ./sweep.sh
```

## License

The Laravel framework is open-sourced software licensed under the [MIT license](https://opensource.org/licenses/MIT).
