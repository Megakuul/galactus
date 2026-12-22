# gpu-demo: decisions

| # | Decision | Reason | Rejected |
|---|---|---|---|
| D1 | C with the Vulkan API directly, compute shader | One source file, two build dependencies (headers, loader) plus glslang; builds in seconds | wgpu (hundreds of crates), a graphics pipeline (render pass, image layouts: three times the code for the same proof) |
| D2 | Shader embedded as a C array (`glslangValidator --vn`) | The binary needs no data files at run time | loading `.spv` from disk |
| D3 | Exit 77 for "no GPU" | The usual "skipped" status; a CPU device would make the test pass without testing the hardware | passing on lavapipe |
| D4 | No GPU test in `nix flake check` | The build sandbox has no GPU; the test runs as a job on a GPU node | `nix build --option sandbox false` |
