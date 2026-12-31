# For scripts run by `galactus blender`: from galactus_blender import bake
#
# Materials made of nodes (noise, wear on edges, dirt) do not survive an export to
# GLB, only images do. bake draws them into textures the model takes along.
import os
import tempfile
import time

import bpy


def use_cores():
    """As many threads as the job may use cores now, which changes while it runs:
    with more of them than that a render takes many times as long."""
    n = len(os.sched_getaffinity(0))
    try:
        with open("/sys/fs/cgroup/cpu.max") as f:
            most, period = f.read().split()
        if most != "max":
            n = min(n, max(1, round(int(most) / int(period))))
    except (OSError, ValueError):
        pass
    r = bpy.context.scene.render
    r.threads_mode, r.threads = "FIXED", n


def _principled(mat):
    return next((n for n in mat.node_tree.nodes if n.type == "BSDF_PRINCIPLED"), None) if mat and mat.node_tree else None


def _output(mat):
    t = mat.node_tree
    return next((n for n in t.nodes if n.type == "OUTPUT_MATERIAL" and n.is_active_output), None) or t.nodes.new("ShaderNodeOutputMaterial")


def _select(objs):
    bpy.ops.object.select_all(action="DESELECT")
    for o in objs:
        o.select_set(True)
    bpy.context.view_layer.objects.active = objs[0]


def _show(mat, channel):
    """Makes mat glow in one channel; returns what takes that back."""
    t, p = mat.node_tree, _principled(mat)
    out = _output(mat)
    before = out.inputs["Surface"].links[0].from_socket if out.inputs["Surface"].is_linked else None
    em = t.nodes.new("ShaderNodeEmission")
    made = [em]

    def plug(name, to):
        s = p.inputs[name]
        if s.is_linked:
            t.links.new(s.links[0].from_socket, to)
        elif to.type == "RGBA":
            to.default_value = tuple(s.default_value)[:3] + (1,)
        else:
            to.default_value = s.default_value

    if channel == "color":
        plug("Base Color", em.inputs["Color"])
    elif channel == "glow":
        plug("Emission Color", em.inputs["Color"])
        plug("Emission Strength", em.inputs["Strength"])
    else:
        c = t.nodes.new("ShaderNodeCombineColor")
        made.append(c)
        c.inputs[0].default_value = 1
        plug("Roughness", c.inputs[1])
        plug("Metallic", c.inputs[2])
        t.links.new(c.outputs[0], em.inputs["Color"])
    t.links.new(em.outputs[0], out.inputs["Surface"])

    def undo():
        for n in made:
            t.nodes.remove(n)
        if before:
            t.links.new(before, out.inputs["Surface"])
    return undo


def bake(objects, name="baked", size=2048, samples=16, occlusion=True):
    """Gives all objects together one material with textures of size x size
    pixels: colour, normals, and occlusion, roughness and metal in one. Call it
    last, before the export. Every material needs a Principled BSDF. Modifiers
    are applied. Objects that share a mesh, such as wheels, share their place in
    the texture, which leaves more pixels for the rest. Transparent parts and
    things that need more pixels are better baked in a call of their own."""
    objects = [o for o in objects if o.type == "MESH" and len(o.data.polygons)]
    sc = bpy.context.scene
    if bpy.context.object and bpy.context.object.mode != "OBJECT":
        bpy.ops.object.mode_set(mode="OBJECT")
    changed = [o for o in objects if o.modifiers]
    if changed:
        _select(changed)
        bpy.ops.object.convert(target="MESH")
    first = {}
    for o in objects:
        first.setdefault(o.data.name, o)
    objs = list(first.values())
    blank = bpy.data.materials.new("blank")
    if not blank.node_tree:
        blank.use_nodes = True
    for o in objs:
        if not o.data.materials:
            o.data.materials.append(blank)
        for i, m in enumerate(o.data.materials):
            if not _principled(m):
                print(f"bake: {m.name if m else 'an empty slot'} of {o.name} has no Principled BSDF and turns out plain", flush=True)
                o.data.materials[i] = blank
        layer = o.data.uv_layers.get("baked") or o.data.uv_layers.new(name="baked")
        layer.active = True
    _select(objs)
    bpy.ops.object.mode_set(mode="EDIT")
    bpy.ops.mesh.select_all(action="SELECT")
    bpy.ops.uv.smart_project(angle_limit=1.15, island_margin=0.0, scale_to_bounds=False)
    bpy.ops.uv.select_all(action="SELECT")
    bpy.ops.uv.average_islands_scale()
    bpy.ops.uv.pack_islands(margin_method="FRACTION", margin=max(2.0 / size, 0.001), rotate=True)
    bpy.ops.object.mode_set(mode="OBJECT")

    mats = list({m for o in objs for m in o.data.materials})
    was = sc.render.engine, sc.cycles.samples
    sc.render.engine, sc.cycles.samples = "CYCLES", samples
    sc.render.bake.use_selected_to_active = False
    sc.render.bake.margin = max(4, size // 256)

    def draw(channel, kind, data):
        img = bpy.data.images.new(f"{name}-{channel}", size, size, alpha=False)
        img.colorspace_settings.name = "Non-Color" if data else "sRGB"
        targets = []
        for m in mats:
            n = m.node_tree.nodes.new("ShaderNodeTexImage")
            n.image = img
            m.node_tree.nodes.active = n
            targets.append((m, n))
        undo = [_show(m, channel) for m in mats] if kind == "EMIT" else []
        print(f"bake: {channel}, {size} pixels, {len(objs)} objects", flush=True)
        _select(objs)
        # Only occlusion is noisy; the rest needs a few samples for smooth edges.
        sc.cycles.samples = samples if kind == "AO" else min(samples, 6)
        began = time.time()
        use_cores()
        bpy.ops.object.bake(type=kind, use_clear=True)
        print(f"bake: {channel} took {time.time() - began:.0f} s", flush=True)
        for u in undo:
            u()
        for m, n in targets:
            m.node_tree.nodes.remove(n)
        return img

    color = draw("color", "EMIT", False)
    surface = draw("surface", "EMIT", True)
    normal = draw("normal", "NORMAL", True)
    glows = any(_principled(m).inputs["Emission Strength"].default_value > 0 and
                (_principled(m).inputs["Emission Color"].is_linked or max(_principled(m).inputs["Emission Color"].default_value[:3]) > 0) for m in mats)
    glow = draw("glow", "EMIT", False) if glows else None
    if occlusion:
        import numpy as np
        ao = draw("occlusion", "AO", True)
        a, s = np.empty(size * size * 4, np.float32), np.empty(size * size * 4, np.float32)
        ao.pixels.foreach_get(a)
        surface.pixels.foreach_get(s)
        s[0::4] = a[0::4]
        surface.pixels.foreach_set(s)
        bpy.data.images.remove(ao)
    sc.render.engine, sc.cycles.samples = was

    where = tempfile.mkdtemp()
    mat = bpy.data.materials.new(name)
    if not mat.node_tree:
        mat.use_nodes = True
    mat.use_backface_culling = True  # else games draw every face twice
    t, p = mat.node_tree, _principled(mat)

    def texture(img):
        img.filepath_raw, img.file_format = os.path.join(where, img.name + ".png"), "PNG"
        img.save()
        n = t.nodes.new("ShaderNodeTexImage")
        n.image = img
        return n.outputs[0]

    t.links.new(texture(color), p.inputs["Base Color"])
    split = t.nodes.new("ShaderNodeSeparateColor")
    t.links.new(texture(surface), split.inputs[0])
    t.links.new(split.outputs[1], p.inputs["Roughness"])
    t.links.new(split.outputs[2], p.inputs["Metallic"])
    bump = t.nodes.new("ShaderNodeNormalMap")
    t.links.new(texture(normal), bump.inputs["Color"])
    t.links.new(bump.outputs[0], p.inputs["Normal"])
    if glow:
        t.links.new(texture(glow), p.inputs["Emission Color"])
        p.inputs["Emission Strength"].default_value = 1
    if occlusion:  # the exporter looks for a group with this name
        g = bpy.data.node_groups.get("glTF Material Output") or bpy.data.node_groups.new("glTF Material Output", "ShaderNodeTree")
        if "Occlusion" not in [i.name for i in g.interface.items_tree]:
            g.interface.new_socket("Occlusion", in_out="INPUT", socket_type="NodeSocketFloat")
        n = t.nodes.new("ShaderNodeGroup")
        n.node_tree = g
        t.links.new(split.outputs[0], n.inputs["Occlusion"])
    for o in objs:
        o.data.materials.clear()
        o.data.materials.append(mat)
        o.data.polygons.foreach_set("material_index", [0] * len(o.data.polygons))
        for layer in [l.name for l in o.data.uv_layers if l.name != "baked"]:
            o.data.uv_layers.remove(o.data.uv_layers[layer])
    return mat
