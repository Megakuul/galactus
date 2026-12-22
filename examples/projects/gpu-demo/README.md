# gpu-demo

The smallest honest GPU test: a Vulkan compute shader renders a 256x128
gradient headless, the program reads the image back, compares every pixel
with the CPU's answer, and writes it as `build/gradient.ppm`. It exists to
exercise `galactus run --gpu --gpu-api vulkan`.

## Commands

```sh
nix develop -c make test       # build and run; exit 0 = the GPU's image is correct
nix build                      # ./result/bin/gpu-demo OUT.ppm
nix flake check                # builds only: the build sandbox has no GPU
```

From a Galactus session:

```sh
galactus run --gpu --gpu-api vulkan -- make test
galactus fetch build/gradient.ppm
```

Exit status 77 means "skipped": no Vulkan driver, or only a CPU
implementation (llvmpipe/lavapipe). `GPU_DEMO_ALLOW_CPU=1` accepts a CPU
device, for trying the program on a machine without a GPU; the test is not
meaningful then.

## Requirements on the machine

Linux with a Vulkan driver the loader finds. On NixOS that is
`hardware.graphics.enable = true` (drivers in `/run/opengl-driver`), which
the devShell's loader searches. Elsewhere set `VK_DRIVER_FILES` to the
driver's ICD json. macOS is not supported (it would need MoltenVK).

## Verified

On the development machine (NixOS, AMD Radeon RX 7800 XT, RADV) `make test`
in the devShell and the packaged binary both rendered on the GPU and passed;
with only lavapipe visible it exited 77.
