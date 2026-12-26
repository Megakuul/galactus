# Run by `galactus shrink3d` in Blender: makes a light version of a 3D model
# and pictures of both. What the triangles lose goes into the textures: every
# texture is baked from the original onto the light mesh.
#
#   blender -b -P shrink.py -- ORIGINAL OUTDIR '{"faces": 50000, ...}'
import json
import math
import os
import sys
import time

import bpy
import numpy as np
from mathutils import Matrix, Vector

SRC, OUT, OPTS = sys.argv[sys.argv.index("--") + 1:][:3]
OPTS = json.loads(OPTS)
FACES, TEXTURE = OPTS["faces"], OPTS["texture"]
START = time.time()
notes = []


# Beside what Blender writes, which is a lot. Only when told to: Blender may
# have a descriptor of that number for itself.
progress = os.fdopen(9, "w") if os.environ.get("SHRINK3D_PROGRESS") == "9" else sys.stderr


def say(text):
    print(f"shrink3d: {text} ({time.time() - START:.0f} s)", file=progress, flush=True)


def load(path):
    """Imports a model into an empty scene and returns its meshes."""
    bpy.ops.wm.read_factory_settings(use_empty=True)
    kind = os.path.splitext(path)[1].lower()
    if kind in (".glb", ".gltf"):
        bpy.ops.import_scene.gltf(filepath=path)
    elif kind == ".fbx":
        bpy.ops.import_scene.fbx(filepath=path)
    elif kind == ".obj":
        bpy.ops.wm.obj_import(filepath=path)
    elif kind == ".stl":
        bpy.ops.wm.stl_import(filepath=path)
    elif kind in (".usdz", ".usd", ".usdc"):
        bpy.ops.wm.usd_import(filepath=path)
    else:
        raise SystemExit(f"shrink3d: cannot read {kind} files")
    # The importer makes shapes for bones that are no part of the model.
    hidden = {o for c in bpy.data.collections if c.name.startswith("glTF_not_exported") for o in c.objects}
    out = [o for o in bpy.context.scene.objects if o.type == "MESH" and o not in hidden and len(o.data.polygons)]
    if not out:
        raise SystemExit("shrink3d: there is no mesh in the file")
    return out


def triangles(me):
    me.calc_loop_triangles()
    return len(me.loop_triangles)


def count(objs):
    return sum(triangles(o.data) for o in objs)


def used_images():
    out = set()
    for m in bpy.data.materials:
        if m.users and m.node_tree:
            out |= {n.image for n in m.node_tree.nodes if n.type == "TEX_IMAGE" and n.image and n.image.size[0]}
    return out


# ------------------------------------------------------------------ pictures


def corners(objs):
    deps = bpy.context.evaluated_depsgraph_get()
    pts = []
    for o in objs:
        ev = o.evaluated_get(deps)
        me = ev.to_mesh()
        co = np.empty(len(me.vertices) * 3, np.float32)
        me.vertices.foreach_get("co", co)
        m = np.array(ev.matrix_world, np.float32)
        co = co.reshape(-1, 3) @ m[:3, :3].T + m[:3, 3]
        pts += [co.min(0), co.max(0)]
        ev.to_mesh_clear()
    pts = np.array(pts)
    return pts.min(0), pts.max(0)


SIDE = 560
VIEWS = [("front", (0.5, -1, 0.3)), ("back", (-0.5, 1, 0.3)), ("left", (1, 0, 0)), ("top", (0.02, -0.3, 1))]
# A third of the picture, from the front and from behind: where, seen from the camera.
CLOSE = [("front", 0, 0.28), ("front", 0, -0.05), ("front", 0, -0.3), ("back", 0, 0.2)]


def stage(box):
    lo, hi = (Vector(v.tolist()) for v in box)
    size = (hi - lo).length or 1
    sc = bpy.context.scene
    sc.render.engine = "CYCLES"
    sc.cycles.device = "CPU"
    sc.cycles.samples = 24
    sc.cycles.use_denoising = False
    sc.cycles.seed = 1
    sc.render.resolution_x = sc.render.resolution_y = SIDE
    sc.render.film_transparent = True
    sc.render.image_settings.file_format = "PNG"
    sc.render.image_settings.color_mode = "RGBA"
    sc.view_settings.view_transform = "Standard"
    for o in [o for o in sc.objects if o.type == "LIGHT"]:
        o.hide_render = True
    world = bpy.data.worlds.new("stage")
    sc.world = world
    if not world.node_tree:
        world.use_nodes = True
    bg = next(n for n in world.node_tree.nodes if n.type == "BACKGROUND")
    bg.inputs["Color"].default_value = (0.8, 0.85, 0.9, 1)
    bg.inputs["Strength"].default_value = 0.7
    sun = bpy.data.objects.new("stage-sun", bpy.data.lights.new("stage-sun", "SUN"))
    sun.data.energy = 3
    sun.rotation_euler = (math.radians(50), 0, math.radians(35))
    cam = bpy.data.objects.new("stage-cam", bpy.data.cameras.new("stage-cam"))
    cam.data.type = "ORTHO"
    cam.data.clip_start, cam.data.clip_end = size * 0.01, size * 10
    for o in (sun, cam):
        sc.collection.objects.link(o)
    sc.camera = cam
    return cam, (lo + hi) / 2, size


def shoot(cam, mid, size, direction, scale, right=0, up=0):
    d = Vector(direction).normalized()
    turn = (-d).to_track_quat("-Z", "Y")
    cam.rotation_euler = turn.to_euler()
    cam.location = mid + d * size * 3 + turn @ Vector((right * size, up * size, 0))
    cam.data.ortho_scale = size * scale
    path = os.path.join(OUT, "shot.png")
    bpy.context.scene.render.filepath = path
    bpy.ops.render.render(write_still=True)
    img = bpy.data.images.load(path)
    img.colorspace_settings.name = "Non-Color"
    px = np.empty(SIDE * SIDE * 4, np.float32)
    img.pixels.foreach_get(px)
    bpy.data.images.remove(img)
    os.remove(path)
    return px.reshape(SIDE, SIDE, 4)


def pictures(box):
    cam, mid, size = stage(box)
    where = dict(VIEWS)
    whole = [shoot(cam, mid, size, d, 1.02) for _, d in VIEWS]
    close = [shoot(cam, mid, size, where[v], 0.3, r, u) for v, r, u in CLOSE]
    return whole, close


def flat(px):
    a = px[..., 3:]
    return px[..., :3] * a + 0.55 * (1 - a)


def differences(a, b):
    """Per picture: how far colours are apart where the object is, in percent, and how much of its outline."""
    out = []
    for x, y in zip(a, b):
        mx, my = x[..., 3] > 0.5, y[..., 3] > 0.5
        both, either = mx & my, mx | my
        colour = float(np.abs(x[..., :3] - y[..., :3])[both].mean()) if both.any() else 0.0
        out.append([round(colour * 100, 1), round(float((mx ^ my).sum() / max(either.sum(), 1)) * 100, 1)])
    return out


def write_jpeg(px, path):
    """px: rows from the bottom up, RGB."""
    h, w = px.shape[:2]
    img = bpy.data.images.new("sheet", w, h)
    img.colorspace_settings.name = "Non-Color"
    img.pixels.foreach_set(np.dstack([px, np.ones((h, w))]).astype(np.float32).ravel())
    save(img, path, "JPEG", 88)
    bpy.data.images.remove(img)


def sheet(a, b, path):
    """The original above, the light one below."""
    gap = 8
    row = lambda pics: np.hstack([np.pad(flat(p), ((0, 0), (0, gap), (0, 0)), constant_values=1) for p in pics])
    top, low = row(a), row(b)
    write_jpeg(np.vstack([low, np.ones((gap, top.shape[1], 3)), top]), path)


# ------------------------------------------------------------------ textures


def save(img, path, kind, quality=90):
    img.filepath_raw = path
    img.file_format = kind
    img.save(filepath=path, quality=quality)


def output(mat):
    nodes = mat.node_tree.nodes
    return next((n for n in nodes if n.type == "OUTPUT_MATERIAL" and n.is_active_output), None) or nodes.new("ShaderNodeOutputMaterial")


def principled(mat):
    if not mat or not mat.node_tree:
        return None
    return next((n for n in mat.node_tree.nodes if n.type == "BSDF_PRINCIPLED"), None)


def occlusion(mat):
    for n in mat.node_tree.nodes:
        if n.type == "GROUP" and "Occlusion" in n.inputs and n.inputs["Occlusion"].is_linked:
            return n
    return None


def source(socket):
    return socket.links[0].from_socket if socket.is_linked else None


class Channels:
    """What a material of the original is made of, for baking one channel at a time."""

    def __init__(self, mat):
        self.mat = mat
        self.p = principled(mat)
        self.images = [n.image for n in mat.node_tree.nodes if n.type == "TEX_IMAGE" and n.image and n.image.size[0]] if self.p else []
        self.size = max([max(i.size) for i in self.images], default=TEXTURE)

    def has(self, *names):
        return bool(self.p) and any(self.p.inputs[n].is_linked for n in names)

    def wanted(self):
        if not self.p:
            return []
        out = ["normal", "hits"]
        if self.has("Base Color"):
            out.append("color")
        if self.has("Alpha"):
            out.append("alpha")
        if self.has("Metallic", "Roughness") or occlusion(self.mat):
            out.append("orm")
        if self.has("Emission Color"):
            out.append("emission")
        return out

    def show(self, channel):
        """Makes the original glow in one channel."""
        t = self.mat.node_tree
        em = t.nodes.new("ShaderNodeEmission")

        def plug(name, to):
            s = self.p.inputs[name]
            if s.is_linked:
                t.links.new(source(s), to)
            else:
                v = s.default_value
                to.default_value = v if to.type == "VALUE" else (tuple(v) if s.type == "RGBA" else (v, v, v, 1))

        if channel == "hits":
            em.inputs["Color"].default_value = (1, 1, 1, 1)
        elif channel == "orm":
            c = t.nodes.new("ShaderNodeCombineColor")
            c.inputs[0].default_value = 1
            g = occlusion(self.mat)
            if g:
                t.links.new(source(g.inputs["Occlusion"]), c.inputs[0])
            plug("Roughness", c.inputs[1])
            plug("Metallic", c.inputs[2])
            t.links.new(c.outputs[0], em.inputs["Color"])
        else:
            plug({"color": "Base Color", "alpha": "Alpha", "emission": "Emission Color"}[channel], em.inputs["Color"])
        t.links.new(em.outputs[0], output(self.mat).inputs["Surface"])


def plain(data):
    return "Non-Color" if data else "sRGB"


GRID = 512


def uv_cover(objs):
    """How many triangles use each place of the texture, on a coarse grid; None
    when some lie outside of it. Counts what is well inside of a triangle."""
    n = GRID
    seen = np.zeros((n, n), np.uint16)
    for o, slots in objs:
        me = o.data
        if not me.uv_layers:
            return None
        me.calc_loop_triangles()
        k = len(me.loop_triangles)
        loops = np.empty(k * 3, np.int32)
        me.loop_triangles.foreach_get("loops", loops)
        mats = np.empty(k, np.int32)
        me.loop_triangles.foreach_get("material_index", mats)
        uv = np.empty(len(me.loops) * 2, np.float32)
        me.uv_layers.active.uv.foreach_get("vector", uv)
        tri = uv.reshape(-1, 2)[loops].reshape(-1, 3, 2)[np.isin(mats, slots)]
        if not len(tri):
            continue
        if tri.min() < -0.001 or tri.max() > 1.001:
            return None
        for a, b, c in tri * n:
            lo = np.maximum(np.floor(np.minimum(np.minimum(a, b), c)), 0).astype(int)
            hi = np.minimum(np.ceil(np.maximum(np.maximum(a, b), c)), n).astype(int)
            area = (b[0] - a[0]) * (c[1] - a[1]) - (b[1] - a[1]) * (c[0] - a[0])
            if abs(area) < 1e-9 or (hi <= lo).any():
                continue
            x, y = np.meshgrid(np.arange(lo[0], hi[0]) + 0.5, np.arange(lo[1], hi[1]) + 0.5)
            u = ((b[0] - a[0]) * (y - a[1]) - (b[1] - a[1]) * (x - a[0])) / area
            v = ((c[0] - b[0]) * (y - b[1]) - (c[1] - b[1]) * (x - b[0])) / area
            inside = (u > 0) & (v > 0) & (1 - u - v > 0)
            seen[lo[1]:hi[1], lo[0]:hi[0]] += inside.astype(np.uint16)
    return seen


def uv_usable(objs):
    """Whether every place of the texture belongs to one place of the model."""
    seen = uv_cover(objs)
    if seen is None:
        return False
    used = (seen > 0).sum()
    return used > 0 and (seen > 1).sum() / used < 0.03


def only(objs, active):
    bpy.ops.object.select_all(action="DESELECT")
    for o in objs:
        o.hide_set(False)
        o.select_set(True)
    bpy.context.view_layer.objects.active = active


def unwrap(objs):
    """New places in the texture for the faces of one material."""
    for o, slots in objs:
        me = o.data
        if not me.uv_layers:
            me.uv_layers.new(name="UVMap")
        mats = np.empty(len(me.polygons), np.int32)
        me.polygons.foreach_get("material_index", mats)
        me.polygons.foreach_set("select", np.isin(mats, slots))
    only([o for o, _ in objs], objs[0][0])
    bpy.ops.object.mode_set(mode="EDIT")
    bpy.context.tool_settings.mesh_select_mode = (False, False, True)
    bpy.ops.uv.smart_project(angle_limit=math.radians(66), island_margin=0.003)
    bpy.ops.object.mode_set(mode="OBJECT")


# ------------------------------------------------------------------ the mesh


def lighten(o, ratio):
    """Fewer triangles. Loose copies of a corner are joined first, or cracks open."""
    import bmesh

    me = o.data
    size = max(o.dimensions) / max(max(map(abs, o.matrix_world.to_scale())), 1e-9) or 1
    bm = bmesh.new()
    bm.from_mesh(me)
    bmesh.ops.remove_doubles(bm, verts=bm.verts, dist=size * 1e-6)
    bm.to_mesh(me)
    bm.free()
    if me.has_custom_normals:
        only([o], o)
        bpy.ops.mesh.customdata_custom_splitnormals_clear()
    mod = o.modifiers.new("lighten", "DECIMATE")
    mod.ratio = ratio
    mod.use_collapse_triangulate = True
    only([o], o)
    bpy.ops.object.modifier_move_to_index(modifier=mod.name, index=0)
    bpy.ops.object.modifier_apply(modifier=mod.name)
    me = o.data
    me.polygons.foreach_set("use_smooth", np.ones(len(me.polygons), bool))
    # Smoothed over the edge of a box, long triangles get streaks no normal map hides.
    me.set_sharp_from_angle(angle=math.radians(60))
    me.update()


def check_hits(name, img, objs):
    """img was baked from an original that is white all over: where it is not
    white, no ray met the original, and no other texture has anything there."""
    seen = uv_cover(objs)
    if seen is None or not seen.any():
        return
    px = np.empty(GRID * GRID * 4, np.float32)
    img.pixels.foreach_get(px)
    missed = 100 * ((px.reshape(GRID, GRID, 4)[..., 0] < 0.5) & (seen > 0)).sum() / (seen > 0).sum()
    if missed > 30:
        raise RuntimeError(f"{missed:.0f} % of material {name} could not be taken over from the original; the result would be useless")
    if missed > 1:
        notes.append(f"{missed:.0f} % of material {name} could not be taken over from the original and may be black: look for it, and use more --faces")


def bake_all(pairs):
    """pairs: (light object, original object). Bakes and gives the light ones their materials."""
    sc = bpy.context.scene
    sc.render.engine = "CYCLES"
    sc.cycles.device = "CPU"
    sc.cycles.samples = 1
    sc.cycles.use_denoising = False
    users = {}  # material of the original -> [(light object, its slots)]
    for low, _ in pairs:
        slots = {}
        for i, s in enumerate(low.material_slots):
            if s.material:
                slots.setdefault(s.material, []).append(i)
        for m, idx in slots.items():
            users.setdefault(m, []).append((low, idx))
    made = {}
    for m, objs in users.items():
        ch = Channels(m)
        new = bpy.data.materials.new(m.name + ".light")
        if not new.node_tree:
            new.use_nodes = True
        if not uv_usable(objs):
            if ch.images:
                notes.append(f"material {m.name}: its texture was used in several places, so the model got new places in one texture; look closely at it")
            unwrap(objs)
            ch.size = TEXTURE  # what was repeated now needs room of its own
        made[m] = (ch, new, {})
    dummy = bpy.data.images.new("unused", 8, 8)
    for channel in ("normal", "hits", "color", "alpha", "orm", "emission"):
        wants = {m for m, (ch, _, _) in made.items() if channel in ch.wanted()}
        if not wants:
            continue
        for m, (ch, new, images) in made.items():
            node = new.node_tree.nodes.get("bake") or new.node_tree.nodes.new("ShaderNodeTexImage")
            node.name = "bake"
            if m in wants:
                want = TEXTURE if channel == "normal" else min(TEXTURE, ch.size)
                # Twice as fine and then averaged, or edges in it get jagged.
                side = GRID if channel == "hits" else want * 2
                img = bpy.data.images.new(f"{m.name}-{channel}", side, side, float_buffer=False)
                img.colorspace_settings.name = plain(channel not in ("color", "emission"))
                images[channel] = img
                if channel != "normal":
                    ch.show(channel)
            node.image = images[channel] if m in wants else dummy
            new.node_tree.nodes.active = node
        first = True
        for low, high in pairs:
            if not any(s.material in wants for s in low.material_slots):
                continue
            old = [s.material for s in low.material_slots]
            for s in low.material_slots:
                if s.material:
                    s.material = made[s.material][1]
            # In the units of the mesh itself, or the scale of the object, of its
            # parents and of its animation decides how far the rays reach.
            stand = low.copy()
            stand.modifiers.clear()
            stand.constraints.clear()
            stand.animation_data_clear()
            stand.parent = None
            stand.matrix_world = Matrix()
            sc.collection.objects.link(stand)
            only([high, stand], stand)
            box = np.array(stand.bound_box)
            size = float((box.max(0) - box.min(0)).max()) or 1
            bpy.ops.object.bake(
                type="NORMAL" if channel == "normal" else "EMIT",
                use_selected_to_active=True,
                cage_extrusion=size * 0.01,
                max_ray_distance=size * 0.03,
                margin=16,
                use_clear=first,
            )
            first = False
            bpy.data.objects.remove(stand)
            for s, m in zip(low.material_slots, old):
                s.material = m
        if channel == "hits":
            for m in wants:
                check_hits(m.name, made[m][2].pop("hits"), users[m])
            continue
        say(f"{channel} is baked")
    for m, (ch, new, images) in made.items():
        finish(ch, new, images)
        for low, idx in users[m]:
            for i in idx:
                low.material_slots[i].material = new
    for m, (_, new, _) in made.items():
        name = m.name
        m.name = name + ".original"
        new.name = name


def halve(img, normal=False):
    w, h = img.size
    px = np.empty(w * h * 4, np.float32)
    img.pixels.foreach_get(px)
    px = px.reshape(h // 2, 2, w // 2, 2, 4).mean((1, 3))
    if normal:
        v = px[..., :3] * 2 - 1
        px[..., :3] = v / np.maximum(np.linalg.norm(v, axis=2, keepdims=True), 1e-6) / 2 + 0.5
    return px


def to_file(px, name, data, kind, quality):
    h, w = px.shape[:2]
    img = bpy.data.images.new(name, w, h, alpha=kind == "PNG")
    img.colorspace_settings.name = plain(data)
    img.pixels.foreach_set(px.astype(np.float32).ravel())
    keep = "".join(c if c.isalnum() else "_" for c in name)
    path = os.path.join(OUT, "textures", f"{len(os.listdir(os.path.join(OUT, 'textures')))}-{keep}.{'png' if kind == 'PNG' else 'jpg'}")
    save(img, path, kind, quality)
    bpy.data.images.remove(img)
    out = bpy.data.images.load(path)
    out.name = name
    out.colorspace_settings.name = plain(data)
    return out


def finish(ch, new, images):
    """The material of the light model: what was baked, and the plain values of the original."""
    if not ch.p:
        return
    t = new.node_tree
    t.nodes.remove(t.nodes["bake"])
    p = principled(new)
    for s in ch.p.inputs:
        if s.name in p.inputs and s.name != "Normal" and hasattr(s, "default_value"):
            p.inputs[s.name].default_value = s.default_value
    new.use_backface_culling = ch.mat.use_backface_culling
    new.surface_render_method = ch.mat.surface_render_method

    def texture(img):
        n = t.nodes.new("ShaderNodeTexImage")
        n.image = img
        return n

    if "color" in images:
        px = halve(images["color"])
        px[..., 3] = 1
        kind = "JPEG"
        if "alpha" in images:
            px[..., 3] = halve(images["alpha"])[..., 0]
            kind = "PNG"
        n = texture(to_file(px, ch.mat.name + "-color", False, kind, 90))
        t.links.new(n.outputs["Color"], p.inputs["Base Color"])
        if "alpha" in images:
            t.links.new(n.outputs["Alpha"], p.inputs["Alpha"])
    if "emission" in images:
        t.links.new(texture(to_file(halve(images["emission"]), ch.mat.name + "-emission", False, "JPEG", 90)).outputs["Color"], p.inputs["Emission Color"])
    if "orm" in images:
        n = texture(to_file(halve(images["orm"]), ch.mat.name + "-orm", True, "JPEG", 90))
        s = t.nodes.new("ShaderNodeSeparateColor")
        t.links.new(n.outputs["Color"], s.inputs[0])
        t.links.new(s.outputs[1], p.inputs["Roughness"])
        t.links.new(s.outputs[2], p.inputs["Metallic"])
        g = occlusion(ch.mat)
        if g:
            n = t.nodes.new("ShaderNodeGroup")
            n.node_tree = g.node_tree
            t.links.new(s.outputs[0], n.inputs["Occlusion"])
    if "normal" in images:
        n = texture(to_file(halve(images["normal"], True), ch.mat.name + "-normal", True, "JPEG", 95))
        m = t.nodes.new("ShaderNodeNormalMap")
        t.links.new(n.outputs["Color"], m.inputs["Color"])
        t.links.new(m.outputs["Normal"], p.inputs["Normal"])
    for img in images.values():
        bpy.data.images.remove(img)


def shrink_images():
    """For a model whose mesh is light enough: only its textures get smaller."""
    for img in used_images():
        w, h = img.size
        if max(w, h) > TEXTURE:
            f = TEXTURE / max(w, h)
            img.scale(max(int(w * f), 1), max(int(h * f), 1))
            img.pack()


def main():
    os.makedirs(os.path.join(OUT, "textures"), exist_ok=True)
    objs = load(SRC)
    was = {"triangles": count(objs), "parts": len(objs), "textures": len(used_images()), "largest_texture": max([max(i.size) for i in used_images()], default=0)}
    say(f"read: {was['triangles']} triangles")
    if not was["textures"]:
        notes.append("the original has no textures; if it should have some, they lay beside the file (.obj, .fbx): export it as .glb, which holds them")
    bare = [o for o in objs if not any(sl.material for sl in o.material_slots)]
    if bare:  # as .stl: without a material there is nothing to bake the relief into
        grey = bpy.data.materials.new("plain")
        if not grey.node_tree:
            grey.use_nodes = True
        for o in bare:
            if o.material_slots:
                o.material_slots[0].material = grey
            else:
                o.data.materials.append(grey)
    moving = any(o.type == "ARMATURE" for o in bpy.data.objects) or bool(bpy.data.actions)
    box = corners(objs)
    before = pictures(box)
    say("the original is drawn")
    for o in [o for o in bpy.data.objects if o.name.startswith("stage-")]:
        bpy.data.objects.remove(o)
    for a in bpy.data.armatures:
        a.pose_position = "REST"
    bpy.context.view_layer.update()

    if was["triangles"] <= FACES:
        notes.append("the mesh was light enough and is unchanged; only textures were made smaller")
        shrink_images()
    else:
        pairs, seen = [], set()
        ratio = FACES / was["triangles"]
        for o in objs:
            if o.data in seen:
                continue  # another copy of a part: it shares the mesh
            seen.add(o.data)
            if o.data.shape_keys:
                notes.append(f"{o.name} keeps its {triangles(o.data)} triangles: it has shapes that change (morph targets)")
                continue
            twins = [x for x in objs if x.data == o.data]
            high = o.copy()
            high.data = o.data.copy()
            high.modifiers.clear()
            high.constraints.clear()
            high.animation_data_clear()
            high.parent = None
            high.matrix_world = Matrix()
            bpy.context.scene.collection.objects.link(high)
            light = o.data.copy()
            light.name, name = o.data.name + ".light", o.data.name
            for x in twins:
                x.data = light
            # A small part keeps a shape: a bolt of 100 triangles is not made one of 3.
            n = triangles(light)
            if n > 200:
                if len(twins) > 1:
                    for x in twins[1:]:
                        x.data = high.data
                lighten(o, max(ratio, 200 / n))
                for x in twins:
                    x.data = o.data
            high.data.name = name + ".original"
            o.data.name = name
            seen.add(o.data)
            pairs.append((o, high))
        say(f"the mesh has {count(objs)} triangles")
        bake_all(pairs)
        for _, high in pairs:
            bpy.data.objects.remove(high)
    for a in bpy.data.armatures:
        a.pose_position = "POSE"

    out = os.path.join(OUT, "model.glb")
    extra = {"export_image_format": "WEBP"} if OPTS["webp"] else {}
    if OPTS["draco"]:
        extra["export_draco_mesh_compression_enable"] = True
    bpy.ops.export_scene.gltf(filepath=out, export_format="GLB", export_animations=moving, **extra)
    say("written")

    # What counts is the file as somebody else reads it.
    again = load(out)
    now = {"triangles": count(again), "parts": len(again), "textures": len(used_images()), "largest_texture": max([max(i.size) for i in used_images()], default=0)}
    after = pictures(box)
    sheet(before[0], after[0], os.path.join(OUT, "overview.jpg"))
    sheet(before[1], after[1], os.path.join(OUT, "details.jpg"))
    diff = differences(before[0], after[0])
    if moving:
        notes.append("it moves (bones or animations): the pictures show one pose only, so play its animations in the game and look at bent joints; if they crease, use more --faces")
    if now["parts"] != was["parts"]:
        notes.append(f"it had {was['parts']} parts and has {now['parts']}")
    with open(os.path.join(OUT, "report.json"), "w") as f:
        json.dump({"before": was, "after": now, "difference": {v: d for (v, _), d in zip(VIEWS, diff)}, "notes": notes}, f)
    say("done")


main()
