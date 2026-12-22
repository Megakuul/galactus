# gpu-demo: requirements

- R1 Render a 256x128 image on a Vulkan device with a compute shader, without a window or display.
- R2 Compare every pixel with the value computed on the CPU; exit 0 only if all match.
- R3 Write the image as a binary PPM to the path given (default `gradient.ppm`).
- R4 Prefer a discrete GPU, then an integrated one. Refuse CPU implementations with exit 77 unless `GPU_DEMO_ALLOW_CPU=1`.
- R5 Build with Nix; the shader is compiled to SPIR-V at build time.

## Out of scope for now

- Graphics pipeline (vertex/fragment) rendering, PNG output.
- macOS (MoltenVK) and Windows.
