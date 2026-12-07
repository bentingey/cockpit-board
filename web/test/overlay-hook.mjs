const target = new URL("../src/overlay.js", import.meta.url).href;
export async function resolve(specifier, context, next) {
	if (specifier === "$overlay") return { url: target, shortCircuit: true };
	return next(specifier, context);
}
