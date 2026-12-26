"""Makes models for TestShrinkInBlender: one GLB for each way of building them
that once came out wrong. Run by Blender; the last argument is a directory."""

import math
import os
import sys

import bpy
import numpy as np

OUT = sys.argv[-1]


def fresh():
    bpy.ops.wm.read_factory_settings(use_empty=True)


def paint(name):
    n = 256
    y, x = np.mgrid[0:n, 0:n]
    c = (x // 32 + y // 32) % 2
    px = np.dstack([0.2 + 0.7 * c, 0.6 - 0.3 * c, 0.3 + 0.2 * c, np.ones((n, n))]).astype(np.float32)
    img = bpy.data.images.new(name, n, n)
    img.pixels.foreach_set(px.ravel())
    img.pack()
    mat = bpy.data.materials.new(name)
    if not mat.node_tree:
        mat.use_nodes = True
    t = mat.node_tree
    tex = t.nodes.new("ShaderNodeTexImage")
    tex.image = img
    t.links.new(tex.outputs[0], next(n for n in t.nodes if n.type == "BSDF_PRINCIPLED").inputs["Base Color"])
    return mat


def ball(name, mat, at=(0, 0, 0), scale=(1, 1, 1), detail=96):
    bpy.ops.mesh.primitive_uv_sphere_add(segments=detail * 2, ring_count=detail, location=at)
    o = bpy.context.object
    o.name, o.scale = name, scale
    o.data.materials.append(mat)
    co = np.empty(len(o.data.vertices) * 3, np.float32)
    o.data.vertices.foreach_get("co", co)
    co = co.reshape(-1, 3)
    co *= (1 + 0.02 * np.sin(co * 25).prod(1))[:, None]
    o.data.vertices.foreach_set("co", co.ravel())
    return o


def write(name):
    bpy.ops.export_scene.gltf(filepath=os.path.join(OUT, name + ".glb"), export_format="GLB", export_animations=True)


for name, scale in {"plain": (1, 1, 1), "large": (60, 90, 50), "tiny": (0.01, 0.01, 0.01), "mirrored": (-10, 10, 10)}.items():
    fresh()
    ball("Body", paint("paint"), scale=scale)
    write(name)

# Four wheels that are one mesh, below a parent with a scale of its own.
fresh()
body = ball("Body", paint("paint"), scale=(2, 1, 0.5))
root = bpy.data.objects.new("Car", None)
bpy.context.scene.collection.objects.link(root)
first = ball("Wheel", paint("rubber"), detail=48)
wheels = [first] + [first.copy() for _ in range(3)]
for i, w in enumerate(wheels):
    if i:
        bpy.context.scene.collection.objects.link(w)
        w.name = f"Wheel{i}"
    w.location = ((-1.2, 1.2)[i % 2], (-1, 1)[i // 2], -0.5)
    w.scale = (0.4, 0.15, 0.4)
for o in [body, *wheels]:
    o.parent = root
root.scale = (20, 20, 20)
write("wheels")

# A part that moves by itself, with its scale in the animation.
fresh()
o = ball("Heart", paint("paint"), scale=(30, 30, 30))
for frame, s in ((1, 30), (20, 36), (40, 30)):
    o.scale = (s, s, s)
    o.rotation_euler = (0, 0, math.radians(frame))
    o.keyframe_insert("scale", frame=frame)
    o.keyframe_insert("rotation_euler", frame=frame)
write("beating")
