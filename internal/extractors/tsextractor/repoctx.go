package tsextractor

import (
	"github.com/enola-labs/enola/internal/extractors/tsutil"
)

type tsFrameworks struct {
	isNextJS, isVue, isNuxt, isSvelteKit, isEmber, isReactNav, isAngular bool
	// isReact is a React dependency in package.json, Next.js or not.
	isReact bool
	// appDirs are the packages that are applications whose every use this extractor
	// reads, repo-relative, "" for the repository root: Next.js apps, and React apps
	// with an entry file. The reachability pass gives a verdict only inside them; a
	// library's code is called by whoever consumes it. See reach.go.
	appDirs []string
	orms    ormFlags
	// nextDirs are the packages of a workspace that are Next.js apps, repo-relative,
	// where the repository's own root is not one (see frameworkPackageDirs).
	nextDirs []string
	// nextRoots are the directories a Next.js app's pages/ and app/ routers live in,
	// repo-relative ("" for the repository root): each Next.js package, and the root
	// or the TypeScript root when that is one.
	nextRoots []string
	// svelteKitDirs are the packages of a workspace that are SvelteKit apps,
	// repo-relative, where the repository's own root and TypeScript root are not
	// one (see frameworkPackageDirs). Empty when isSvelteKit already holds.
	svelteKitDirs []string
}

// svelteKitFile reports whether relFile belongs to a SvelteKit app: the whole
// repository, or one of its SvelteKit packages.
func (fw tsFrameworks) svelteKitFile(relFile string) bool {
	return fw.isSvelteKit || inPackageDir(relFile, fw.svelteKitDirs)
}

type repoCtx struct {
	tsFrameworks
	graphqlServer      graphqlServerContext
	knownFiles         map[string]bool
	files              *tsFileIndex
	nuxtAutoComponents map[string]string
	barrels            map[string]string // "<folder>.<Name>" -> the symbol its index re-exports; see barrel.go
	stars              *starExports      // what each module exports, re-exports followed; see barrel.go
	grpcStubs          *grpcStubIndex
	requestHelpers     *requestHelperIndex // exported request helpers, by file; see importedwrapper.go
	axiosBases         axiosBaseIndex      // exported axios instances with a base, by file; see axiosbase.go
}

type callScope struct {
	kinds          *tsutil.KindTable
	src            []byte
	dir, className string
	importMap      map[string]string
	values         map[string]string // module-scope names, for a value reference (valuerefs.go)
	files          *tsFileIndex
	bound          *localNames // what the file's functions bind (localnames.go)
	fieldTypes     map[string]string
	memberRoots    map[string]string
	returnTypes    map[string]string
	ioBindings     map[string]bool
	drizzle        bool
	typeNames      *typeNameCache
	// dataFields are the class's fields that hold a value, not a function: a
	// reference to one is a read, not a call (classDataFields).
	dataFields map[string]bool
	// ownMethods are the methods and accessors the class body declares: reading a
	// getter runs it, so `this.owner.x` calls owner when owner is one.
	ownMethods map[string]bool
	// methodReturns are the class's methods' annotated return types, qualified
	// (classMethodReturnTypes).
	methodReturns map[string]string
	// copies are the types of a body's bindings that tsLocalTypes gives none
	// (copytypes.go).
	copies map[int32]string
}

func (c *extractCtx) callScope(kinds *tsutil.KindTable, className string, fieldTypes map[string]string) callScope {
	if c.typeNames == nil {
		c.typeNames = &typeNameCache{}
	}
	return callScope{
		typeNames:   c.typeNames,
		kinds:       kinds,
		src:         c.src,
		dir:         c.dir,
		className:   className,
		importMap:   c.importMap,
		values:      c.values,
		files:       c.files,
		bound:       c.bound,
		fieldTypes:  fieldTypes,
		memberRoots: c.memberRoots,
		returnTypes: c.returnTypes,
		ioBindings:  c.ioBindings,
		drizzle:     c.orms.drizzle,
	}
}
