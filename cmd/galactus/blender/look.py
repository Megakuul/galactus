# Run by `galactus blender` in Blender: draws a model from several sides, close
# up and as grey clay, and says what is known to go wrong with models.
#
#   blender -b -P look.py -- OUTDIR MODEL...
import glob
import itertools
import json
import math
import os
import sys

import bpy
import numpy as np
from mathutils import Vector

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from galactus_blender import use_cores

OUT, *MODELS = sys.argv[sys.argv.index("--") + 1:]
NEAR = [n.strip().lower() for n in os.environ.get("LOOK_NEAR", "").split(",") if n.strip()][:6]
QUICK = os.environ.get("LOOK_QUICK") == "true"
SIDE = 620
COUNT = itertools.count(1)
# Where the camera is, seen from the model: its front looks towards -Y.
AROUND = [("front left", (0.75, -1, 0.42)), ("front", (0, -1, 0.05)), ("left side", (1, 0, 0.05)),
          ("back right", (-0.75, 1, 0.42)), ("back", (0, 1, 0.05)), ("top", (0, -0.01, 1))]


def load(path):
    kind = os.path.splitext(path)[1].lower()
    if kind == ".blend":
        bpy.ops.wm.open_mainfile(filepath=path)
    else:
        bpy.ops.wm.read_factory_settings(use_empty=True)
        read = {".glb": bpy.ops.import_scene.gltf, ".gltf": bpy.ops.import_scene.gltf, ".fbx": bpy.ops.import_scene.fbx,
                ".obj": bpy.ops.wm.obj_import, ".stl": bpy.ops.wm.stl_import, ".usdz": bpy.ops.wm.usd_import}
        read[kind](filepath=path)
    # The importer makes shapes for bones that are no part of the model.
    hidden = {o for c in bpy.data.collections if c.name.startswith("glTF_not_exported") for o in c.objects}
    out = [o for o in bpy.context.scene.objects if o.type == "MESH" and o not in hidden and not o.hide_render and len(o.data.polygons)]
    for o in bpy.context.scene.objects:
        o.hide_render = o not in out and o.type not in ("EMPTY", "ARMATURE")
    return out


def boxes(objs):
    deps = bpy.context.evaluated_depsgraph_get()
    out = []
    for o in objs:
        ev = o.evaluated_get(deps)
        me = ev.to_mesh()
        co = np.empty(len(me.vertices) * 3, np.float32)
        me.vertices.foreach_get("co", co)
        m = np.array(ev.matrix_world, np.float32)
        co = co.reshape(-1, 3) @ m[:3, :3].T + m[:3, 3]
        me.calc_loop_triangles()
        out.append((co.min(0), co.max(0), len(me.loop_triangles), np.vstack([co[::max(1, len(co) // 2000)], co[co.argmin(0)], co[co.argmax(0)]])))
        ev.to_mesh_clear()
    return out


def material(name, build):
    m = bpy.data.materials.new(name)
    if not m.node_tree:
        m.use_nodes = True
    t = m.node_tree
    t.nodes.clear()
    t.links.new(build(t), t.nodes.new("ShaderNodeOutputMaterial").inputs["Surface"])
    return m


def clay(t):
    """Grey, and red where one sees the back of a face: game engines leave these out."""
    grey, red, mix = t.nodes.new("ShaderNodeBsdfDiffuse"), t.nodes.new("ShaderNodeEmission"), t.nodes.new("ShaderNodeMixShader")
    grey.inputs["Color"].default_value = (0.35, 0.35, 0.35, 1)
    red.inputs["Color"].default_value = (1, 0, 0, 1)
    t.links.new(t.nodes.new("ShaderNodeNewGeometry").outputs["Backfacing"], mix.inputs[0])
    t.links.new(grey.outputs[0], mix.inputs[1])
    t.links.new(red.outputs[0], mix.inputs[2])
    return mix.outputs[0]


def floor(t):
    n = t.nodes.new("ShaderNodeBsdfDiffuse")
    n.inputs["Color"].default_value = (0.3, 0.3, 0.3, 1)
    return n.outputs[0]


def stage(lo, hi):
    size = float(np.linalg.norm(hi - lo)) or 1
    sc = bpy.context.scene
    sc.render.engine = "CYCLES"
    sc.cycles.device = "CPU"
    sc.cycles.samples = 20
    try:
        sc.cycles.denoiser, sc.cycles.use_denoising = "OPENIMAGEDENOISE", True
        sc.cycles.denoising_quality, sc.cycles.denoising_prefilter = "FAST", "NONE"
    except TypeError:  # built without it
        sc.cycles.samples, sc.cycles.use_denoising = 64, False
    sc.render.resolution_x = sc.render.resolution_y = SIDE
    sc.render.resolution_percentage = 100
    sc.render.film_transparent = True
    sc.render.use_persistent_data = True
    sc.render.image_settings.file_format = "PNG"
    sc.render.image_settings.color_mode = "RGBA"
    sc.view_settings.view_transform = "Standard"
    world = bpy.data.worlds.new("look")
    sc.world = world
    if not world.node_tree:
        world.use_nodes = True
    t = world.node_tree
    bg = next(n for n in t.nodes if n.type == "BACKGROUND")
    bg.inputs["Color"].default_value = (0.8, 0.85, 0.9, 1)
    bg.inputs["Strength"].default_value = 0.8
    # Surroundings to reflect, or metal is black.
    found = [f for d in [bpy.utils.system_resource("DATAFILES", path="studiolights/world")] if d for f in glob.glob(os.path.join(d, "courtyard.*"))]
    if found:
        env = t.nodes.new("ShaderNodeTexEnvironment")
        env.image = bpy.data.images.load(found[0])
        t.links.new(env.outputs[0], bg.inputs["Color"])
    sun = bpy.data.objects.new("look-sun", bpy.data.lights.new("look-sun", "SUN"))
    sun.data.energy, sun.data.angle = 3, 0.03
    sun.rotation_euler = (math.radians(48), 0, math.radians(35))
    cam = bpy.data.objects.new("look-cam", bpy.data.cameras.new("look-cam"))
    cam.data.lens = 70
    cam.data.clip_start, cam.data.clip_end = size * 0.005, size * 90
    bpy.ops.mesh.primitive_plane_add(size=size * 60, location=((lo[0] + hi[0]) / 2, (lo[1] + hi[1]) / 2, lo[2] - size * 0.0005))
    ground = bpy.context.object
    ground.data.materials.append(material("look-ground", floor))  # a shadow catcher takes twice as long
    for o in (sun, cam):
        sc.collection.objects.link(o)
    sc.camera = cam
    return cam, ground, Vector(((lo + hi) / 2).tolist()), size


def plainly():
    """Even white light, in which shapes read better than under a sky; returns what takes that back."""
    t = bpy.context.scene.world.node_tree
    bg = next(n for n in t.nodes if n.type == "BACKGROUND")
    was = [l.from_socket for l in bg.inputs["Color"].links]
    for l in list(bg.inputs["Color"].links):
        t.links.remove(l)
    old = tuple(bg.inputs["Color"].default_value)
    bg.inputs["Color"].default_value = (0.7, 0.7, 0.7, 1)

    def undo():
        bg.inputs["Color"].default_value = old
        for s in was:
            t.links.new(s, bg.inputs["Color"])
    return undo


def flat(img):
    """A texture as one more picture of a sheet."""
    c = img.copy()
    c.scale(SIDE, SIDE)
    px = np.empty(SIDE * SIDE * 4, np.float32)
    c.pixels.foreach_get(px)
    bpy.data.images.remove(c)
    px = px.reshape(SIDE, SIDE, 4)
    px[..., 3] = 1
    return px


def shoot(cam, lo, hi, mid, points, direction, part=None):
    """part: a place in the box, 0 to 1 along each axis; the nearest of points is seen from close up."""
    d = Vector(direction).normalized()
    turn = (-d).to_track_quat("-Z", "Y")
    cam.rotation_euler = turn.to_euler()
    if part:
        at = lo + (hi - lo) * np.array(part)
        at = Vector(points[np.argmin(((points - at) ** 2).sum(1))].tolist())
        reach = max(float(np.linalg.norm(hi - lo)) * 0.13, 1e-6)
        cam.location = at + d * reach * cam.data.lens / 18
    else:
        # As near as it goes with everything in the picture, and in its middle.
        half = 18 / cam.data.lens * 0.94
        p = (points - np.array(mid)) @ np.array(turn.to_matrix())  # x, y and depth as the camera sees them
        at = np.zeros(2)
        for _ in range(8):
            far = (p[:, 2] + np.abs(p[:, :2] - at).max(1) / half).max()
            seen = (p[:, :2] - at) / (far - p[:, 2:])
            at += (seen.max(0) + seen.min(0)) / 2 * far
        far = (p[:, 2] + np.abs(p[:, :2] - at).max(1) / half).max()
        cam.location = mid + turn @ Vector((float(at[0]), float(at[1]), float(far)))
    print(f"looking: picture {next(COUNT)}", flush=True)
    use_cores()
    path = os.path.join(OUT, ".shot.png")
    bpy.context.scene.render.filepath = path
    bpy.ops.render.render(write_still=True)
    img = bpy.data.images.load(path)
    img.colorspace_settings.name = "Non-Color"
    px = np.empty(SIDE * SIDE * 4, np.float32)
    img.pixels.foreach_get(px)
    bpy.data.images.remove(img)
    os.remove(path)
    return px.reshape(SIDE, SIDE, 4)


def sheet(shots, path):
    """Three in a row, the first above."""
    rows = []
    for i in range(0, len(shots), 3):
        row = [np.pad(p[..., :3] * p[..., 3:] + 0.6 * (1 - p[..., 3:]), ((0, 8), (0, 8), (0, 0)), constant_values=1) for p in shots[i:i + 3]]
        row += [np.ones_like(row[0])] * (3 - len(row) if len(shots) > 3 else 0)
        rows.append(np.hstack(row))
    px = np.vstack(rows[::-1])  # Blender counts lines from below
    h, w = px.shape[:2]
    img = bpy.data.images.new("sheet", w, h)
    img.colorspace_settings.name = "Non-Color"
    img.pixels.foreach_set(np.dstack([px, np.ones((h, w))]).astype(np.float32).ravel())
    img.filepath_raw, img.file_format = path, "JPEG"
    img.save(filepath=path, quality=90)
    bpy.data.images.remove(img)


def floating(parts, size):
    """Groups of objects whose boxes touch each other; more than one means that something hangs in the air."""
    group = list(range(len(parts)))

    def top(i):
        while group[i] != i:
            i = group[i]
        return i
    near = size * 0.004
    for i, (alo, ahi, *_) in enumerate(parts):
        for j in range(i):
            blo, bhi = parts[j][:2]
            if (alo - near <= bhi).all() and (blo - near <= ahi).all():
                group[top(i)] = top(j)
    out = {}
    for i in range(len(parts)):
        out.setdefault(top(i), []).append(i)
    return sorted(out.values(), key=len, reverse=True)


def look(path):
    name = os.path.splitext(os.path.basename(path))[0]
    objs = load(path)
    if not objs:
        return {"file": os.path.basename(path), "notes": ["there is no mesh in it"], "pictures": []}
    parts = boxes(objs)
    lo, hi = np.min([p[0] for p in parts], 0), np.max([p[1] for p in parts], 0)
    mats = {s.material for o in objs for s in o.material_slots if s.material}
    images = {n.image for m in mats if m.node_tree for n in m.node_tree.nodes if n.type == "TEX_IMAGE" and n.image}
    plain = [m.name for m in mats if m.node_tree and not any(n.type == "TEX_IMAGE" for n in m.node_tree.nodes)]
    sc = bpy.context.scene
    moves = sorted(a.name for a in bpy.data.actions)
    first, last = (min(a.frame_range[0] for a in bpy.data.actions), max(a.frame_range[1] for a in bpy.data.actions)) if moves else (0, 0)
    cam, ground, mid, size = stage(lo, hi)
    points = np.vstack([p[3] for p in parts])
    pictures = []

    def write(shots, what):
        pictures.append(f"{name}-{what}.jpg")
        sheet(shots, os.path.join(OUT, pictures[-1]))

    write([shoot(cam, lo, hi, mid, points, d) for _, d in AROUND], "around")
    front, rear = AROUND[0][1], AROUND[3][1]
    unknown = []
    if NEAR:
        near = []
        for want in NEAR:
            found = [i for i, o in enumerate(objs) if want in o.name.lower()]
            if not found:
                unknown.append(want)
                continue
            spot = parts[next((i for i in found if objs[i].name.lower() == want), found[0])]
            # From the side of the model it is at, or the rest hides it.
            at = ((spot[0] + spot[1]) / 2 - np.array(mid)) / np.maximum(hi - lo, 1e-6)
            y = 1 if at[1] > 0 else -1
            aside = (math.copysign(1.2, at[0]), 0.6 * y, 0.25) if abs(at[0]) > 0.2 else (-0.75 * y, y, 0.42)
            near.append(shoot(cam, lo, hi, mid, spot[3], aside))
        if near:
            write(near, "near")
    if QUICK:
        return report(path, parts, objs, mats, images, hi - lo, moves, ["no object is called: " + ", ".join(unknown)] if unknown else [], pictures)
    shots = [shoot(cam, lo, hi, mid, points, front, (0.7, 0.12, 0.6)), shoot(cam, lo, hi, mid, points, front, (0.8, 0.5, 0.4)), shoot(cam, lo, hi, mid, points, rear, (0.35, 0.88, 0.6))]
    layer = bpy.context.view_layer
    layer.material_override = material("look-clay", clay)
    ground.hide_render = True
    light = plainly()
    bare = [shoot(cam, lo, hi, mid, points, d) for d in (front, rear, (0.8, -1, -0.5))]
    ground.hide_render = False
    layer.material_override = None
    light()
    write(shots + bare, "details")
    if images:
        write([flat(i) for i in sorted(images, key=lambda i: i.name)[:6]], "textures")
    if moves and last > first:
        frames = []
        for i in range(6):
            sc.frame_set(round(first + (last - first) * i / 5))
            frames.append(shoot(cam, lo, hi, mid, points, front))
        write(frames, "moves")

    notes = ["no object is called: " + ", ".join(unknown)] if unknown else []
    red = max(float(((p[..., 0] > 0.6) & (p[..., 1] < 0.25) & (p[..., 3] > 0.5)).sum() / max((p[..., 3] > 0.5).sum(), 1)) for p in bare[:2])
    if red > 0.002:
        notes.append(f"{red * 100:.1f} % of what one sees are backs of faces (red in the clay pictures): a game leaves them out. Recalculate the normals to the outside, give open sheets a thickness")
    groups = floating(parts, size)
    if len(groups) > 1:
        loose = [objs[i].name for g in groups[1:] for i in g]
        notes.append("not touching the rest: " + ", ".join(loose[:8]) + (f" and {len(loose) - 8} more" if len(loose) > 8 else ""))
    if plain:
        notes.append(f"{len(plain)} of {len(mats)} materials have no texture and look like plastic from close up: " + ", ".join(sorted(plain)[:8]) + ". Nodes that are no image do not survive the export: bake them")
    if not mats:
        notes.append("it has no material")
    if abs(float(lo[2])) > size * 0.02:
        notes.append(f"its lowest point is at height {float(lo[2]):.2f}, not on the ground")
    return report(path, parts, objs, mats, images, hi - lo, moves, notes, pictures)


def report(path, parts, objs, mats, images, size, moves, notes, pictures):
    return {"file": os.path.basename(path), "triangles": sum(p[2] for p in parts), "objects": len(objs), "materials": len(mats), "textures": len(images),
            "largest_texture": max([max(i.size) for i in images], default=0), "size": [round(float(v), 3) for v in size], "moves": moves, "notes": notes, "pictures": pictures}


reports = []
for model in MODELS:
    print(f"looking at {os.path.basename(model)}", flush=True)
    reports.append(look(model))
with open(os.path.join(OUT, "report.json"), "w") as f:
    json.dump(reports, f)
