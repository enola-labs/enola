import axios from "axios";

// The default-export form, imported under a name of the importer's choosing.
export default axios.create({ baseURL: "/api/v2/" });
