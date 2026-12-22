# make          build ./gpu-demo
# make test     run it: needs a GPU with Vulkan (exit 77 = skipped, no GPU)
# make install  PREFIX=...

CC      ?= cc
CFLAGS  ?= -O2 -Wall -Wextra -Werror -std=c11
PREFIX  ?= /usr/local
LDLIBS  += -lvulkan

gpu-demo: src/main.c build/gradient.spv.h
	$(CC) $(CFLAGS) -Ibuild -o $@ src/main.c $(LDFLAGS) $(LDLIBS)

build/gradient.spv.h: src/gradient.comp
	@mkdir -p build
	glslangValidator -V --target-env vulkan1.1 --vn gradient_spv -o $@ $<

test: gpu-demo
	./gpu-demo build/gradient.ppm

install: gpu-demo
	install -Dm755 gpu-demo $(PREFIX)/bin/gpu-demo

clean:
	rm -rf build gpu-demo

.PHONY: test install clean
