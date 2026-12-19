"use client";

import * as React from "react";

/**
 * 动态背景（参考 chainreactors.ai 的观感自研实现，不复制其代码）。
 *
 * 画面构成，全部由单个片元着色器程序化生成，不加载任何图片：
 *   1. 近黑底 + 极轻颗粒
 *   2. 右下角一团缓慢呼吸的绯红光晕（fbm 扭曲，避免"纯圆斑"的廉价感）
 *   3. 光晕里向上的链式火星（多层噪声阈值，越靠中心越亮）
 *   4. 稀薄星点 + 极慢闪烁
 *   5. 四周暗角
 *
 * 设计约束：
 *   - 只画底，不碰任何 UI；层级 z-0、pointer-events-none
 *   - prefers-reduced-motion 时画一帧静止画面
 *   - 页面不可见时停 rAF，省电
 *   - DPR 上限 1.5，低端机不烧 GPU
 */

const VERT = `
attribute vec2 aPos;
void main() { gl_Position = vec4(aPos, 0.0, 1.0); }
`;

const FRAG = `
precision highp float;
uniform vec2 uRes;
uniform float uTime;
uniform float uIntensity;

float hash(vec2 p) {
  return fract(sin(dot(p, vec2(127.1, 311.7))) * 43758.5453123);
}
float vnoise(vec2 p) {
  vec2 i = floor(p), f = fract(p);
  f = f * f * (3.0 - 2.0 * f);
  float a = hash(i), b = hash(i + vec2(1.0, 0.0));
  float c = hash(i + vec2(0.0, 1.0)), d = hash(i + vec2(1.0, 1.0));
  return mix(mix(a, b, f.x), mix(c, d, f.x), f.y);
}
float fbm(vec2 p) {
  float s = 0.0, a = 0.5;
  for (int i = 0; i < 5; i++) { s += a * vnoise(p); p *= 2.03; a *= 0.5; }
  return s;
}

void main() {
  vec2 res = uRes;
  vec2 uv = gl_FragCoord.xy / res;
  vec2 p = (gl_FragCoord.xy - 0.5 * res) / res.y;   // 以高度归一，-0.5..0.5 纵向
  float t = uTime;

  // ── 底色：近黑，带一点暖调，纯黑会显得"空" ────────────────────────────
  vec3 col = vec3(0.012, 0.009, 0.010);

  // ── 右下角主光团：位置固定在 (0.58, -0.62)，呼吸 + fbm 扭曲 ───────────
  vec2 gc = vec2(0.55, -0.58);
  float breathe = 0.92 + 0.08 * sin(t * 0.32);
  vec2 q = p - gc;
  float warp = fbm(q * 2.1 + vec2(t * 0.05, -t * 0.08));
  float d = length(q * vec2(1.0, 1.18)) + warp * 0.42;
  float core = smoothstep(0.85 * breathe, 0.02, d);       // 最内层：白热
  float halo = smoothstep(1.30 * breathe, 0.10, d);       // 外层：绯红晕

  vec3 crimson = vec3(1.00, 0.16, 0.19);
  vec3 ember = vec3(1.00, 0.44, 0.30);
  col += crimson * pow(halo, 2.6) * 0.95 * uIntensity;
  col += ember * pow(core, 2.2) * 0.95 * uIntensity;
  col += vec3(1.0, 0.90, 0.84) * pow(core, 9.0) * 0.85 * uIntensity;

  // 左下角一颗更弱的光团，避免画面只靠一个光源（参考站也是两处亮）
  vec2 gc2 = vec2(-0.52, -0.70);
  float d2 = length((p - gc2) * vec2(1.0, 1.15)) + warp * 0.5;
  float halo2 = smoothstep(1.05 * breathe, 0.05, d2);
  col += crimson * pow(halo2, 3.6) * 0.28 * uIntensity;

  // ── 链式火星：三层不同尺度的噪声，整体向上漂 + 轻微横向摆动 ───────────
  float sparks = 0.0;
  for (int i = 0; i < 3; i++) {
    float fi = float(i);
    // 越靠上越稀（火星升起来会散开），纵向拉伸做出拖尾
    vec2 sp = p * vec2(38.0 + fi * 22.0, 16.0 + fi * 9.0);
    sp += vec2(sin(t * 0.4 + fi * 2.1) * 0.9, -t * (1.1 + 0.5 * fi));
    float n = vnoise(sp) * 0.55 + vnoise(sp * 2.7) * 0.45;
    float m = smoothstep(0.86, 1.0, n);
    sparks += pow(m, 5.0) * (0.85 - 0.22 * fi);
  }
  vec3 sparkCol = mix(vec3(1.0, 0.92, 0.86), vec3(1.0, 0.42, 0.34), smoothstep(0.0, 1.0, halo * 0.9));
  col += sparkCol * sparks * (0.20 + 2.60 * halo) * uIntensity;

  // ── 星点：圆点（不是格子），稀疏、极慢闪烁 ──────────────────────────
  vec2 gcell = gl_FragCoord.xy / res.y * 96.0;
  vec2 idc = floor(gcell);
  vec2 fr = fract(gcell) - 0.5;
  float rh = hash(idc);
  float rad = 0.06 + 0.10 * hash(idc + 11.7);
  float dotm = smoothstep(rad, 0.0, length(fr));
  float tw = 0.55 + 0.45 * sin(t * 1.4 + rh * 6.283);
  float star = step(0.42, rh) * dotm * tw * (0.55 + 0.9 * hash(idc + 3.3));
  col += vec3(0.86, 0.88, 0.94) * star * (1.0 - halo * 0.8);

  // ── 暗角 + 细颗粒（压掉色带，让大面积暗部不死板） ────────────────────
  float vig = 1.0 - 0.55 * smoothstep(0.42, 1.22, length(p * vec2(1.0, 1.06)));
  col *= vig;
  col += (hash(gl_FragCoord.xy + fract(t) * 64.0) - 0.5) * 0.014;

  gl_FragColor = vec4(max(col, 0.0), 1.0);
}
`;

export function DynamicBackdrop({ intensity = 1 }: { intensity?: number }) {
  const ref = React.useRef<HTMLCanvasElement | null>(null);

  React.useEffect(() => {
    const canvas = ref.current;
    if (!canvas) return;

    const gl = (canvas.getContext("webgl", { antialias: false, alpha: false, depth: false }) ||
      canvas.getContext("experimental-webgl")) as WebGLRenderingContext | null;
    if (!gl) return;

    const compile = (type: number, src: string) => {
      const s = gl.createShader(type)!;
      gl.shaderSource(s, src);
      gl.compileShader(s);
      if (!gl.getShaderParameter(s, gl.COMPILE_STATUS)) {
        console.warn("[bg] shader:", gl.getShaderInfoLog(s));
        return null;
      }
      return s;
    };

    const vs = compile(gl.VERTEX_SHADER, VERT);
    const fs = compile(gl.FRAGMENT_SHADER, FRAG);
    if (!vs || !fs) return;

    const prog = gl.createProgram()!;
    gl.attachShader(prog, vs);
    gl.attachShader(prog, fs);
    gl.linkProgram(prog);
    if (!gl.getProgramParameter(prog, gl.LINK_STATUS)) return;
    gl.useProgram(prog);

    const buf = gl.createBuffer();
    gl.bindBuffer(gl.ARRAY_BUFFER, buf);
    gl.bufferData(
      gl.ARRAY_BUFFER,
      new Float32Array([-1, -1, 3, -1, -1, 3]),
      gl.STATIC_DRAW,
    );
    const aPos = gl.getAttribLocation(prog, "aPos");
    gl.enableVertexAttribArray(aPos);
    gl.vertexAttribPointer(aPos, 2, gl.FLOAT, false, 0, 0);

    const uRes = gl.getUniformLocation(prog, "uRes");
    const uTime = gl.getUniformLocation(prog, "uTime");
    const uIntensity = gl.getUniformLocation(prog, "uIntensity");

    const resize = () => {
      const dpr = Math.min(window.devicePixelRatio || 1, 1.5);
      const w = Math.max(1, Math.floor(canvas.clientWidth * dpr));
      const h = Math.max(1, Math.floor(canvas.clientHeight * dpr));
      if (canvas.width !== w || canvas.height !== h) {
        canvas.width = w;
        canvas.height = h;
      }
      gl.viewport(0, 0, w, h);
      gl.uniform2f(uRes, w, h);
    };

    const reduce = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    const t0 = performance.now();
    let raf = 0;

    const draw = (now: number) => {
      resize();
      gl.uniform1f(uTime, (now - t0) / 1000);
      gl.uniform1f(uIntensity, intensity);
      gl.drawArrays(gl.TRIANGLES, 0, 3);
    };

    const loop = (now: number) => {
      draw(now);
      raf = requestAnimationFrame(loop);
    };

    if (reduce) {
      draw(t0 + 1200);
    } else {
      raf = requestAnimationFrame(loop);
    }

    const onVisibility = () => {
      if (reduce) return;
      if (document.hidden) {
        cancelAnimationFrame(raf);
        raf = 0;
      } else if (!raf) {
        raf = requestAnimationFrame(loop);
      }
    };
    document.addEventListener("visibilitychange", onVisibility);
    window.addEventListener("resize", resize);

    return () => {
      cancelAnimationFrame(raf);
      document.removeEventListener("visibilitychange", onVisibility);
      window.removeEventListener("resize", resize);
      gl.deleteProgram(prog);
      gl.deleteShader(vs);
      gl.deleteShader(fs);
      gl.deleteBuffer(buf);
    };
  }, [intensity]);

  return (
    <canvas
      ref={ref}
      aria-hidden
      className="pointer-events-none fixed inset-0 -z-10 h-full w-full"
      style={{ display: "block" }}
    />
  );
}
