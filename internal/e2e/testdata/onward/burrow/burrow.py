import random
import sys

W, H = 60, 20


def reachable(grid, a, b):
    """Whether b can be reached from a."""
    seen = [a]
    grew = True
    while grew:
        grew = False
        for y in range(H):
            for x in range(W):
                if (x, y) in seen or grid[y][x] == "#":
                    continue
                for dx, dy in ((1, 0), (-1, 0), (0, 1), (0, -1)):
                    if (x + dx, y + dy) in seen:
                        seen.append((x, y))
                        grew = True
                        break
    return b in seen


def dig(rng):
    while True:
        grid = [["#" if x in (0, W - 1) or y in (0, H - 1) or rng.random() < 0.33 else "." for x in range(W)] for y in range(H)]
        start, end = (1, 1), (W - 2, H - 2)
        grid[1][1] = grid[H - 2][W - 2] = "."
        if reachable(grid, start, end):
            return grid, start, end


def place(rng, grid, n, taken):
    out = []
    while len(out) < n:
        p = (rng.randrange(W), rng.randrange(H))
        if grid[p[1]][p[0]] == "." and p not in taken and p not in out:
            out.append(p)
    return out


class Game:
    def __init__(self, seed=None):
        self.rng = random.Random(seed)
        self.level, self.gold = 1, 0
        self.enter()

    def enter(self):
        self.grid, self.me, self.exit = dig(self.rng)
        self.coins = place(self.rng, self.grid, 5, [self.me, self.exit])
        self.moles = place(self.rng, self.grid, 4, [self.me, self.exit])

    def step(self, key):
        dx, dy = {"w": (0, -1), "s": (0, 1), "a": (-1, 0), "d": (1, 0)}[key]
        x, y = self.me[0] + dx, self.me[1] + dy
        if self.grid[y][x] != "#":
            self.me = (x, y)
        if self.me in self.coins:
            self.coins.remove(self.me)
            self.gold += 1
        for i, (mx, my) in enumerate(self.moles):
            dx, dy = self.rng.choice([(1, 0), (-1, 0), (0, 1), (0, -1)])
            if self.grid[my + dy][mx + dx] != "#":
                self.moles[i] = (mx + dx, my + dy)
        if self.me in self.moles:
            return "dead"
        if self.me == self.exit:
            self.level += 1
            self.enter()
        return "on"

    def draw(self):
        rows = [row[:] for row in self.grid]
        rows[self.exit[1]][self.exit[0]] = ">"
        for x, y in self.coins:
            rows[y][x] = "$"
        for x, y in self.moles:
            rows[y][x] = "m"
        rows[self.me[1]][self.me[0]] = "@"
        return "\n".join("".join(r) for r in rows) + f"\nlevel {self.level}  gold {self.gold}"


def main():
    game = Game()
    while True:
        print(game.draw())
        if game.step(input("> ")) == "dead":
            print("A mole got you.")
            sys.exit()


if __name__ == "__main__":
    main()
