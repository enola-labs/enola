package facts

import "testing"

func TestSignature(t *testing.T) {
	for _, c := range []struct {
		name   string
		src    string
		python bool
		want   string
	}{
		{"go", "func (s *Store) Add(ff ...Fact) (int, error) {\n\treturn 0, nil\n}\n", false, "func (s *Store) Add(ff ...Fact) (int, error)"},
		{"go one line", "func f() int { return 1 }\n", false, "func f() int"},
		{"go struct param", "func f(x struct{ a int }) {\n}\n", false, "func f(x struct{ a int })"},
		{"go type", "type Store struct {\n\tn int\n}\n", false, "type Store struct"},
		{"python", "def place(self, items: list[str], *, user: int = 0) -> Order:\n    \"\"\"Doc.\"\"\"\n    return x\n", true, "def place(self, items: list[str], *, user: int = 0) -> Order"},
		{"python multi-line", "async def place(\n    self,\n    items: dict[str, int],\n) -> None:\n    pass\n", true, "async def place(self, items: dict[str, int]) -> None"},
		{"python one line", "def f(a): return a\n", true, "def f(a)"},
		{"python class", "class Cart(Base, metaclass=Meta):\n    pass\n", true, "class Cart(Base, metaclass=Meta)"},
		{"python bare class", "class Cart:\n    pass\n", true, "class Cart"},
		{"java", "@Override\npublic List<String> names(int a)\n    throws IOException {\n  return null;\n}\n", false, "public List<String> names(int a) throws IOException"},
		{"java abstract", "abstract void run(int a);\n", false, "abstract void run(int a)"},
		{"c brace below", "static int\nparse(const char *s)\n{\n  return 0;\n}\n", false, "static int parse(const char *s)"},
		{"rust", "#[inline]\npub fn get<T: Clone>(&self, k: &str) -> Option<T>\nwhere\n    T: Default,\n{\n    None\n}\n", false, "pub fn get<T: Clone>(&self, k: &str) -> Option<T> where T: Default"},
		{"ruby", "def place(items, user: nil)\n  x\nend\n", false, "def place(items, user: nil)"},
		{"ts arrow", "export const place = async (items: Item[]): Promise<void> => {\n  x\n}\n", false, "export const place = async (items: Item[]): Promise<void>"},
		{"kotlin abstract", "internal abstract fun binds(\n    a: A,\n    b: B,\n): Repo\n", false, "internal abstract fun binds(a: A, b: B): Repo"},
		{"kotlin expression", "fun plugins() = plugins.mapKeys { it }\n", false, "fun plugins()"},
		{"csharp expression", "private static int Parse(string s) => int.Parse(s);\n", false, "private static int Parse(string s)"},
		{"csharp default", "public void Run(int a = 1) {\n}\n", false, "public void Run(int a = 1)"},
		{"ts const", "export const place = (a: number): number => a + 1\n", false, "export const place = (a: number): number"},
		{"python default", "def f(a=1, b: int = 2) -> X:\n    pass\n", true, "def f(a=1, b: int = 2) -> X"},
		{"ts default object", "export async function create(\n  inline: Config = {},\n  narrate: (text: string) => void,\n): Promise<Server> {\n  x\n}\n", false, "export async function create(inline: Config = {}, narrate: (text: string) => void): Promise<Server>"},
		{"ruby body", "def place(items)\n  total = 0\n  items.each { |i| total += i }\nend\n", false, "def place(items)"},
		{"scala", "def f(a: Int): Int =\n  a + 1\n", false, "def f(a: Int): Int"},
		{"java annotation args", "@RequestMapping(value = \"/x\",\n    method = GET)\npublic String list(Model m) {\n  return x;\n}\n", false, "public String list(Model m)"},
		{"swift return below", "func load(id: Int)\n    -> Item? {\n  nil\n}\n", false, "func load(id: Int) -> Item?"},
		{"empty span", "", false, ""},
	} {
		end := 1
		for _, b := range c.src {
			if b == '\n' {
				end++
			}
		}
		if got := Signature([]byte(c.src), 1, end, c.python); got != c.want {
			t.Errorf("%s: Signature = %q, want %q", c.name, got, c.want)
		}
	}
}
